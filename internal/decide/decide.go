// Package decide chooses how a Secret gets its restic endpoint, from what the standalone and the Secret say.
package decide

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

// Facts is what's known when deciding. Attachable and All are fetched only when Decide asks for them.
type Facts struct {
	// Name is the endpoint name the Secret's identity maps to.
	Name string
	// AnnotatedRepository is the repository ID an annotation pins, if any.
	AnnotatedRepository string
	// RecordedRepository is the repository ID the Secret records, if any.
	RecordedRepository string
	// HasSource is whether a ReplicationSource names the Secret.
	HasSource bool
	// Endpoints are the instance's endpoints.
	Endpoints []futo.Endpoint
	// Held is the credential the Secret holds, if any.
	Held *Credential
	// Shared is a credential for the same endpoint held elsewhere: another managed Secret, or one rotated or
	// created but not yet written.
	Shared *Credential
	// Attachable is the attachable repositories, or nil if not fetched.
	Attachable []futo.Repository
	// All is every repository in the account as the standalone lists it, or nil if not fetched.
	All []futo.Repository
	// AttachableAfter is the attachable repositories listed again after All, or nil if not fetched.
	AttachableAfter []futo.Repository
	// EndpointsAfter is the instance's endpoints listed again after AttachableAfter, or nil if not fetched.
	EndpointsAfter []futo.Endpoint
	// CreateHeldOff is set while a create for Name with an unknown outcome may still be running.
	CreateHeldOff bool
	// NewRepositoriesHeldOff is set while a create from before the operator started may still be running.
	NewRepositoriesHeldOff bool
	// RotationStopped, if set, is why the endpoint mustn't be rotated at all.
	RotationStopped *Refusal
	// RotationLimited, if set, is why the endpoint can't be rotated yet.
	RotationLimited *Refusal
}

// Credential is an endpoint secret held somewhere.
type Credential struct {
	EndpointID string
	Secret     string
	// Wrong is whether probes have shown the listener rejects it.
	Wrong bool
}

// Kind is what to do.
type Kind int

const (
	// Keep the Secret's credential.
	Keep Kind = iota
	// Copy the shared credential into the Secret.
	Copy
	// Rotate the endpoint's secret.
	Rotate
	// Attach creates the endpoint for an existing repository.
	Attach
	// Create creates the endpoint with a new repository.
	Create
	// NeedAttachable means Facts.Attachable must be fetched first.
	NeedAttachable
	// NeedAll means Facts.All must be fetched first.
	NeedAll
	// NeedAttachableAfter means Facts.AttachableAfter must be fetched, after Facts.All.
	NeedAttachableAfter
	// NeedEndpointsAfter means Facts.EndpointsAfter must be fetched, after Facts.AttachableAfter.
	NeedEndpointsAfter
	// Refuse means doing nothing; the Refusal says why.
	Refuse
)

func (k Kind) String() string {
	return [...]string{"Keep", "Copy", "Rotate", "Attach", "Create", "NeedAttachable", "NeedAll", "NeedAttachableAfter", "NeedEndpointsAfter", "Refuse"}[k]
}

// Reasons for refusing.
const (
	ReasonConflictingPins     = "ConflictingPins"
	ReasonEndpointReplaced    = "EndpointReplaced"
	ReasonAppendOnly          = "AppendOnly"
	ReasonServedElsewhere     = "RepositoryServedElsewhere"
	ReasonRepositoryNotFound  = "RepositoryNotFound"
	ReasonAmbiguousRepository = "AmbiguousRepository"
	ReasonRestoreOnly         = "NoRepositoryToRestore"
	ReasonNameTaken           = "RepositoryNameTaken"
	ReasonIncompleteListing   = "IncompleteListing"
	ReasonCreatePending       = "CreatePending"
)

// Refusal is why nothing is done.
type Refusal struct {
	Reason  string
	Message string
}

// Action is what to do.
type Action struct {
	Kind Kind
	// Endpoint is the endpoint to keep, copy for or rotate.
	Endpoint futo.Endpoint
	// RepositoryID is the repository to attach.
	RepositoryID string
	// Secret is the credential to copy.
	Secret  string
	Refusal *Refusal
}

func refuse(reason, format string, args ...any) Action {
	return Action{Kind: Refuse, Refusal: &Refusal{Reason: reason, Message: fmt.Sprintf(format, args...)}}
}

// Decide chooses what to do. It never attaches by name or creates while something could still show that
// another repository has the name.
func Decide(f Facts) Action {
	pinned := f.AnnotatedRepository
	if pinned == "" {
		pinned = f.RecordedRepository
	} else if f.RecordedRepository != "" && f.RecordedRepository != pinned {
		return refuse(ReasonConflictingPins, "The repository-id annotation pins repository %s, but the Secret was written for repository %s", pinned, f.RecordedRepository)
	}

	if i := slices.IndexFunc(f.Endpoints, func(e futo.Endpoint) bool { return e.Name == f.Name }); i >= 0 {
		return decideExisting(f, f.Endpoints[i], pinned)
	}

	if pinned != "" {
		if i := slices.IndexFunc(f.Endpoints, func(e futo.Endpoint) bool { return e.RepositoryID == pinned }); i >= 0 {
			return refuse(ReasonServedElsewhere, "Repository %s is served by endpoint %s, not %s", pinned, f.Endpoints[i].Name, f.Name)
		}
	}

	if f.Attachable == nil {
		return Action{Kind: NeedAttachable}
	}

	if pinned != "" {
		i := slices.IndexFunc(f.Attachable, func(r futo.Repository) bool { return r.ID == pinned })
		if i < 0 {
			return refuse(ReasonRepositoryNotFound, "Repository %s isn't in the account, or can't be served", pinned)
		}
		return attach(f, f.Attachable[i])
	}

	var candidates []futo.Repository
	for _, repo := range f.Attachable {
		if repo.Name == f.Name {
			candidates = append(candidates, repo)
		}
	}
	if len(candidates) > 1 {
		return refuse(ReasonAmbiguousRepository, "%d repositories are named %s", len(candidates), f.Name)
	}
	if len(candidates) == 0 && !f.HasSource {
		return refuse(ReasonRestoreOnly, "No repository is named %s, and only ReplicationDestinations name this Secret", f.Name)
	}

	if f.All == nil {
		return Action{Kind: NeedAll}
	}
	if f.AttachableAfter == nil {
		return Action{Kind: NeedAttachableAfter}
	}
	if f.EndpointsAfter == nil {
		return Action{Kind: NeedEndpointsAfter}
	}
	if !sameElements(f.Endpoints, f.EndpointsAfter) || !sameElements(f.Attachable, f.AttachableAfter) {
		return refuse(ReasonIncompleteListing, "The standalone's endpoints or attachable repositories changed while looking for repositories named %s", f.Name)
	}
	if gap := incomplete(f); gap != "" {
		return refuse(ReasonIncompleteListing, "The repository list %s, so it can't show which repositories are named %s", gap, f.Name)
	}
	var named []string
	for _, repo := range f.All {
		if repo.Name == f.Name {
			named = append(named, repo.ID)
		}
	}

	if len(candidates) == 1 {
		if len(named) != 1 || named[0] != candidates[0].ID {
			return refuse(ReasonAmbiguousRepository, "The repositories named %s are %s, and only %s can be attached", f.Name, strings.Join(named, ", "), candidates[0].ID)
		}
		return attach(f, candidates[0])
	}
	if len(named) > 0 {
		return refuse(ReasonNameTaken, "A repository named %s exists but can't be attached: another endpoint or the standalone's own backups use it", f.Name)
	}
	if f.CreateHeldOff || f.NewRepositoriesHeldOff {
		return refuse(ReasonCreatePending, "An earlier create for endpoint %s may still be running", f.Name)
	}
	return Action{Kind: Create}
}

// sameElements reports whether a and b, which have no duplicates, hold the same elements.
func sameElements[T comparable](a, b []T) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(x T) bool { return !slices.Contains(b, x) })
}

// incomplete says how f.All may be missing what FUTO Backups failed to return, or "". The standalone gets the
// account's repositories from FUTO Backups all at once or not at all. When it gets them, it lists them online;
// when it doesn't, it lists only the instance's own backups, from its database and offline. So an online
// repository shows that All has the whole account. Without one, All only has the whole account if there's
// nothing in it but the instance's own backups: no endpoints, and nothing attachable.
//
// The lookup isn't atomic. A repository with the name that isn't attachable is served by an endpoint or is
// one of the instance's own backups. If FUTO Backups answers All, All has it, unless it's renamed during the
// lookup, which is no different from a rename just after it. If FUTO Backups fails to answer, it can't be one of the instance's own backups while
// All is listed, as those are always listed, and the endpoints are the same before Attachable and after
// AttachableAfter. So it's left out of both attachable lists only if someone adds a backup registration for
// it or deletes an endpoint during the lookup.
func incomplete(f Facts) string {
	if i := slices.IndexFunc(f.All, func(r futo.Repository) bool { return r.Offline }); i >= 0 {
		return fmt.Sprintf("has repository %s only from the standalone's database", f.All[i].ID)
	}
	if len(f.All) == 0 && (len(f.Endpoints) > 0 || len(f.Attachable) > 0) {
		return "has nothing from FUTO Backups, although the standalone has endpoints or attachable repositories"
	}
	for _, repo := range f.Attachable {
		if !slices.ContainsFunc(f.All, func(r futo.Repository) bool { return r.ID == repo.ID }) {
			return fmt.Sprintf("leaves out attachable repository %s", repo.ID)
		}
	}
	return ""
}

func attach(f Facts, repo futo.Repository) Action {
	if f.HasSource && repo.AppendOnly {
		return refuse(ReasonAppendOnly, "Repository %s is append-only, so a ReplicationSource can't prune it", repo.ID)
	}
	if f.CreateHeldOff {
		return refuse(ReasonCreatePending, "An earlier create for endpoint %s may still be running", f.Name)
	}
	return Action{Kind: Attach, RepositoryID: repo.ID}
}

func decideExisting(f Facts, endpoint futo.Endpoint, pinned string) Action {
	if pinned != "" && endpoint.RepositoryID != pinned {
		return refuse(ReasonEndpointReplaced, "Endpoint %s serves repository %s, not %s", endpoint.Name, endpoint.RepositoryID, pinned)
	}
	if f.HasSource && endpoint.AppendOnly {
		return refuse(ReasonAppendOnly, "Endpoint %s is append-only, so a ReplicationSource can't prune it", endpoint.Name)
	}
	if f.Held != nil && f.Held.EndpointID == endpoint.ID && !f.Held.Wrong {
		return Action{Kind: Keep, Endpoint: endpoint}
	}
	if f.Shared != nil && f.Shared.EndpointID == endpoint.ID && !f.Shared.Wrong {
		return Action{Kind: Copy, Endpoint: endpoint, Secret: f.Shared.Secret}
	}
	if f.RotationStopped != nil {
		return Action{Kind: Refuse, Refusal: f.RotationStopped}
	}
	if f.RotationLimited != nil {
		return Action{Kind: Refuse, Refusal: f.RotationLimited}
	}
	return Action{Kind: Rotate, Endpoint: endpoint}
}
