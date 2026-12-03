// Package track remembers, in memory, what the operator has observed and done to endpoints: probe results,
// rotations, creates with unknown outcomes, and the latest credential the standalone returned for each
// endpoint. Losing it on restart
// only makes the operator less cautious about rotating, never about creating: no new repository is created
// until the create hold-off has passed after start, in case a create from before is still running.
package track

import (
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/futo-org/volsync-futo-backups/internal/decide"
	"github.com/futo-org/volsync-futo-backups/internal/futo"
)

const (
	// ConfirmAfter is the least time between the first and last of the rejections that make a credential
	// count as wrong.
	ConfirmAfter = time.Minute
	// ConfirmProbes is how many rejections, at least, make a credential count as wrong.
	ConfirmProbes = 3
	// RotationInterval is the least time between rotations of an endpoint.
	RotationInterval = time.Hour
	// CreateHoldOff is how long, by default, after a create with an unknown outcome no other create for that
	// name is made, and after start no new repository is created.
	CreateHoldOff = 10 * time.Minute
)

// Reasons for blocking rotation.
const (
	ReasonRotationLimited = "RotationLimited"
	ReasonRotationStopped = "RotationStopped"
)

// Tracker is safe for concurrent use.
type Tracker struct {
	now     func() time.Time
	started time.Time
	holdOff time.Duration

	mu        sync.Mutex
	rejected  map[credentialKey]*rejection
	rotations map[string]rotation
	stopped   map[string]bool
	creates   map[string]time.Time
	known     map[string]knownCredential
}

type knownCredential struct {
	secret, holder string
}

// New returns a Tracker that takes the time from now, or time.Now if nil, and holds off creates for
// createHoldOff, or CreateHoldOff if 0.
func New(now func() time.Time, createHoldOff time.Duration) *Tracker {
	if now == nil {
		now = time.Now
	}
	if createHoldOff == 0 {
		createHoldOff = CreateHoldOff
	}
	return &Tracker{
		now:       now,
		started:   now(),
		holdOff:   createHoldOff,
		rejected:  map[credentialKey]*rejection{},
		rotations: map[string]rotation{},
		stopped:   map[string]bool{},
		creates:   map[string]time.Time{},
		known:     map[string]knownCredential{},
	}
}

type credentialKey struct {
	endpointID string
	hash       [sha256.Size]byte
}

type rejection struct {
	first, last time.Time
	count       int
}

type rotation struct {
	at     time.Time
	secret credentialKey
}

func key(endpointID, secret string) credentialKey {
	return credentialKey{endpointID: endpointID, hash: sha256.Sum256([]byte(secret))}
}

// Observe records a probe of an endpoint's credential.
func (t *Tracker) Observe(endpointID, secret string, probe futo.Probe) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := key(endpointID, secret)
	switch probe {
	case futo.ProbeWorks, futo.ProbeUninitialized, futo.ProbeRepositoryGone:
		delete(t.rejected, k)
	case futo.ProbeRejected:
		now := t.now()
		r := t.rejected[k]
		if r == nil {
			r = &rejection{first: now}
			t.rejected[k] = r
		}
		r.last = now
		r.count++
		if rot, ok := t.rotations[endpointID]; ok && rot.secret == k && t.wrong(k) {
			t.stopped[endpointID] = true
		}
	}
}

// Wrong reports whether probes have shown the listener rejects the credential.
func (t *Tracker) Wrong(endpointID, secret string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.wrong(key(endpointID, secret))
}

func (t *Tracker) wrong(k credentialKey) bool {
	r := t.rejected[k]
	return r != nil && r.count >= ConfirmProbes && r.last.Sub(r.first) >= ConfirmAfter
}

// Suspected reports whether the credential has been rejected but isn't yet shown to be wrong.
func (t *Tracker) Suspected(endpointID, secret string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := key(endpointID, secret)
	return t.rejected[k] != nil && !t.wrong(k)
}

// Rotated records that the endpoint was rotated to secret.
func (t *Tracker) Rotated(endpointID, secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rotations[endpointID] = rotation{at: t.now(), secret: key(endpointID, secret)}
}

// RotationUnknown records that the endpoint may have been rotated, to a secret that was never returned. It
// counts towards RotationInterval, and forgets the credential known before it.
func (t *Tracker) RotationUnknown(endpointID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rotations[endpointID] = rotation{at: t.now()}
	delete(t.known, endpointID)
}

// RotationStopped returns why the endpoint mustn't be rotated at all, or nil. It stays stopped until the
// operator restarts.
func (t *Tracker) RotationStopped(endpointID string) *decide.Refusal {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stopped[endpointID] {
		return nil
	}
	return &decide.Refusal{
		Reason:  ReasonRotationStopped,
		Message: "The restic endpoints rejected the credential from the last rotation too: check that the restic URL and the API URL lead to the same standalone, then restart the operator",
	}
}

// RotationLimited returns why the endpoint can't be rotated yet, or nil.
func (t *Tracker) RotationLimited(endpointID string) *decide.Refusal {
	t.mu.Lock()
	defer t.mu.Unlock()
	rot, ok := t.rotations[endpointID]
	if !ok || t.now().Sub(rot.at) >= RotationInterval {
		return nil
	}
	return &decide.Refusal{
		Reason:  ReasonRotationLimited,
		Message: fmt.Sprintf("The endpoint was rotated at %s, and can't be rotated again before %s", rot.at.Format(time.RFC3339), rot.at.Add(RotationInterval).Format(time.RFC3339)),
	}
}

// CreateUnknown records that a create for the endpoint name may or may not have happened.
func (t *Tracker) CreateUnknown(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.creates[name] = t.now()
}

// CreateHeldOff reports whether a create for the endpoint name with an unknown outcome is recent.
func (t *Tracker) CreateHeldOff(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	at, ok := t.creates[name]
	if ok && t.now().Sub(at) >= t.holdOff {
		delete(t.creates, name)
		return false
	}
	return ok
}

// NewRepositoriesHeldOff reports whether a create from before the operator started may still be running.
func (t *Tracker) NewRepositoriesHeldOff() bool {
	return t.now().Sub(t.started) < t.holdOff
}

// Remember keeps the latest credential the standalone returned for the endpoint. It's kept after a Secret
// holding it is written, as the cache may not show that Secret yet.
func (t *Tracker) Remember(endpointID, secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.known[endpointID] = knownCredential{secret: secret}
}

// Delivered records that the Secret holder was written with the endpoint's known credential, if no Secret
// was before.
func (t *Tracker) Delivered(endpointID, secret, holder string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if k, ok := t.known[endpointID]; ok && k.secret == secret && k.holder == "" {
		t.known[endpointID] = knownCredential{secret: secret, holder: holder}
	}
}

// Known returns the latest credential the standalone returned for the endpoint, if any, and the Secret it was
// first written to, if it was.
func (t *Tracker) Known(endpointID string) (secret, holder string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k, ok := t.known[endpointID]
	return k.secret, k.holder, ok
}
