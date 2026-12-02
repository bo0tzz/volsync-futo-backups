// Package track remembers, in memory, what the operator has observed and done to endpoints: probe results,
// rotations, creates with unknown outcomes, and credentials not yet written to a Secret. Losing it on restart
// only makes the operator less cautious about rotating, never about creating: a create's outcome is always
// looked for through the API first.
package track

import (
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/bo0tzz/volsync-futo-backups/internal/decide"
	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

const (
	// ConfirmAfter is how long every probe of a credential must be rejected before it counts as wrong.
	ConfirmAfter = time.Minute
	// ConfirmProbes is how many rejections, at least, make a credential count as wrong.
	ConfirmProbes = 3
	// RotationInterval is the least time between rotations away from credentials shown to be wrong.
	RotationInterval = time.Hour
	// CreateHoldOff is how long after a create with an unknown outcome no other create for that name is made.
	CreateHoldOff = 10 * time.Minute
)

// Reasons for blocking rotation.
const (
	ReasonRotationLimited = "RotationLimited"
	ReasonRotationStopped = "RotationStopped"
)

// Tracker is safe for concurrent use.
type Tracker struct {
	// Now returns the current time; it defaults to time.Now.
	Now func() time.Time

	mu        sync.Mutex
	rejected  map[credentialKey]*rejection
	rotations map[string]*rotation
	creates   map[string]time.Time
	pending   map[string]string
}

type credentialKey struct {
	endpointID string
	hash       [sha256.Size]byte
}

type rejection struct {
	first time.Time
	count int
}

type rotation struct {
	at      time.Time
	secret  credentialKey
	stopped bool
}

func key(endpointID, secret string) credentialKey {
	return credentialKey{endpointID: endpointID, hash: sha256.Sum256([]byte(secret))}
}

func (t *Tracker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tracker) init() {
	if t.rejected == nil {
		t.rejected = map[credentialKey]*rejection{}
		t.rotations = map[string]*rotation{}
		t.creates = map[string]time.Time{}
		t.pending = map[string]string{}
	}
}

// Observe records a probe of an endpoint's credential.
func (t *Tracker) Observe(endpointID, secret string, probe futo.Probe) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	k := key(endpointID, secret)
	switch probe {
	case futo.ProbeWorks, futo.ProbeUninitialized, futo.ProbeRepositoryGone:
		delete(t.rejected, k)
	case futo.ProbeRejected:
		r := t.rejected[k]
		if r == nil {
			r = &rejection{first: t.now()}
			t.rejected[k] = r
		}
		r.count++
		if rot := t.rotations[endpointID]; rot != nil && rot.secret == k && t.wrong(k) {
			rot.stopped = true
		}
	}
}

// Wrong reports whether probes have shown the listener rejects the credential.
func (t *Tracker) Wrong(endpointID, secret string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	return t.wrong(key(endpointID, secret))
}

func (t *Tracker) wrong(k credentialKey) bool {
	r := t.rejected[k]
	return r != nil && r.count >= ConfirmProbes && t.now().Sub(r.first) >= ConfirmAfter
}

// Suspected reports whether the credential has been rejected but isn't yet shown to be wrong.
func (t *Tracker) Suspected(endpointID, secret string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	k := key(endpointID, secret)
	return t.rejected[k] != nil && !t.wrong(k)
}

// Rotated records that the endpoint was rotated to secret.
func (t *Tracker) Rotated(endpointID, secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	t.rotations[endpointID] = &rotation{at: t.now(), secret: key(endpointID, secret)}
}

// RotationBlocked returns why the endpoint can't be rotated away from a wrong credential now, or nil.
func (t *Tracker) RotationBlocked(endpointID string) *decide.Refusal {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	rot := t.rotations[endpointID]
	switch {
	case rot == nil:
		return nil
	case rot.stopped:
		return &decide.Refusal{
			Reason:  ReasonRotationStopped,
			Message: "the listener rejected the credential from the last rotation too; check that the restic URL and the API lead to the same standalone, then restart the operator",
		}
	case t.now().Sub(rot.at) < RotationInterval:
		return &decide.Refusal{
			Reason:  ReasonRotationLimited,
			Message: fmt.Sprintf("rotated at %s; the next rotation is allowed at %s", rot.at.Format(time.RFC3339), rot.at.Add(RotationInterval).Format(time.RFC3339)),
		}
	}
	return nil
}

// CreateUnknown records that a create for the endpoint name may or may not have happened.
func (t *Tracker) CreateUnknown(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	t.creates[name] = t.now()
}

// CreateHeldOff reports whether a create for the endpoint name with an unknown outcome is recent.
func (t *Tracker) CreateHeldOff(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	at, ok := t.creates[name]
	if ok && t.now().Sub(at) >= CreateHoldOff {
		delete(t.creates, name)
		return false
	}
	return ok
}

// Hold keeps a credential the standalone returned until a Secret holding it is written.
func (t *Tracker) Hold(endpointID, secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	t.pending[endpointID] = secret
}

// Pending returns the held credential for the endpoint, if any.
func (t *Tracker) Pending(endpointID string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	secret, ok := t.pending[endpointID]
	return secret, ok
}

// Written forgets the held credential once a Secret holds it.
func (t *Tracker) Written(endpointID, secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	if t.pending[endpointID] == secret {
		delete(t.pending, endpointID)
	}
}
