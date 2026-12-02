// Package decide chooses how a Secret gets its restic endpoint, from what the standalone and the Secret say.
package decide

import (
	"fmt"
	"slices"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

// Facts is what's known when deciding. Attachable and Names are fetched only when Decide asks for them.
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
	// Names is the names of every repository in the account, or nil if not fetched.
	Names []string
	// CreateHeldOff is set while a create for Name with an unknown outcome may still be running.
	CreateHeldOff bool
	// RotationBlocked, if set, is why rotating away from a credential that probes showed to be wrong isn't
	// allowed now. A Secret without a credential for the endpoint gets one regardless.
	RotationBlocked *Refusal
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
	// NeedNames means Facts.Names must be fetched first.
	NeedNames
	// Refuse means doing nothing; the Refusal says why.
	Refuse
)

func (k Kind) String() string {
	return [...]string{"Keep", "Copy", "Rotate", "Attach", "Create", "NeedAttachable", "NeedNames", "Refuse"}[k]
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

// Decide chooses what to do. It never asks to create while something could still show the repository exists.
func Decide(f Facts) Action {
	pinned := f.AnnotatedRepository
	if pinned == "" {
		pinned = f.RecordedRepository
	} else if f.RecordedRepository != "" && f.RecordedRepository != pinned {
		return refuse(ReasonConflictingPins, "the annotation pins repository %s but the Secret was written for repository %s", pinned, f.RecordedRepository)
	}

	if i := slices.IndexFunc(f.Endpoints, func(e futo.Endpoint) bool { return e.Name == f.Name }); i >= 0 {
		return decideExisting(f, f.Endpoints[i], pinned)
	}

	if pinned != "" {
		if i := slices.IndexFunc(f.Endpoints, func(e futo.Endpoint) bool { return e.RepositoryID == pinned }); i >= 0 {
			return refuse(ReasonServedElsewhere, "repository %s is served by endpoint %q, not %q", pinned, f.Endpoints[i].Name, f.Name)
		}
	}

	if f.Attachable == nil {
		return Action{Kind: NeedAttachable}
	}

	var candidates []futo.Repository
	for _, repo := range f.Attachable {
		if (pinned != "" && repo.ID == pinned) || (pinned == "" && repo.Name == f.Name) {
			candidates = append(candidates, repo)
		}
	}
	switch {
	case len(candidates) > 1:
		return refuse(ReasonAmbiguousRepository, "%d repositories are named %q", len(candidates), f.Name)
	case len(candidates) == 1:
		if f.HasSource && candidates[0].AppendOnly {
			return refuse(ReasonAppendOnly, "repository %s is append-only, which a ReplicationSource can't prune", candidates[0].ID)
		}
		if f.CreateHeldOff {
			return refuse(ReasonCreatePending, "an earlier create for %q may still be running", f.Name)
		}
		return Action{Kind: Attach, RepositoryID: candidates[0].ID}
	case pinned != "":
		return refuse(ReasonRepositoryNotFound, "repository %s isn't in the account, or can't be served", pinned)
	case !f.HasSource:
		return refuse(ReasonRestoreOnly, "no repository named %q, and only ReplicationDestinations name this Secret", f.Name)
	case f.CreateHeldOff:
		return refuse(ReasonCreatePending, "an earlier create for %q may still be running", f.Name)
	}

	if f.Names == nil {
		return Action{Kind: NeedNames}
	}
	if slices.Contains(f.Names, f.Name) {
		return refuse(ReasonNameTaken, "a repository named %q exists but can't be attached; another endpoint or this instance's own backups use it", f.Name)
	}
	return Action{Kind: Create}
}

func decideExisting(f Facts, endpoint futo.Endpoint, pinned string) Action {
	if pinned != "" && endpoint.RepositoryID != pinned {
		return refuse(ReasonEndpointReplaced, "endpoint %q serves repository %s, not %s", endpoint.Name, endpoint.RepositoryID, pinned)
	}
	if f.HasSource && endpoint.AppendOnly {
		return refuse(ReasonAppendOnly, "endpoint %q is append-only, which a ReplicationSource can't prune", endpoint.Name)
	}
	if f.Held != nil && f.Held.EndpointID == endpoint.ID && !f.Held.Wrong {
		return Action{Kind: Keep, Endpoint: endpoint}
	}
	if f.Shared != nil && f.Shared.EndpointID == endpoint.ID && !f.Shared.Wrong {
		return Action{Kind: Copy, Endpoint: endpoint, Secret: f.Shared.Secret}
	}
	heldWrong := f.Held != nil && f.Held.EndpointID == endpoint.ID && f.Held.Wrong
	if heldWrong && f.RotationBlocked != nil {
		return Action{Kind: Refuse, Refusal: f.RotationBlocked}
	}
	return Action{Kind: Rotate, Endpoint: endpoint}
}
