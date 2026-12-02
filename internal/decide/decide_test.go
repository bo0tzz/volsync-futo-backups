package decide

import (
	"testing"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

const name = "c_ns_s"

var (
	ours      = futo.Endpoint{ID: "e1", Name: name, RepositoryID: "r1"}
	other     = futo.Endpoint{ID: "e2", Name: "laptop", RepositoryID: "r2"}
	worm      = futo.Endpoint{ID: "e3", Name: name, RepositoryID: "r3", AppendOnly: true}
	blocked   = &Refusal{Reason: "RotationLimited", Message: "rotated less than an hour ago"}
	empty     = []futo.Repository{}
	noNames   = []string{}
	unrelated = []futo.Repository{{ID: "r9", Name: "something-else"}}
)

func TestDecide(t *testing.T) {
	tests := []struct {
		name   string
		facts  Facts
		kind   Kind
		reason string
		repo   string
	}{
		{name: "keep the held credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}}, kind: Keep},
		{name: "keep a credential with the right pin", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}, RecordedRepository: "r1", AnnotatedRepository: "r1"}, kind: Keep},
		{name: "rotate a wrong credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1", Wrong: true}}, kind: Rotate},
		{name: "rotate a credential for a replaced endpoint ID", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "old"}}, kind: Rotate},
		{name: "rotate without a credential", facts: Facts{Endpoints: []futo.Endpoint{ours}}, kind: Rotate},
		{name: "copy a shared credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "e1", Secret: "s"}}, kind: Copy},
		{name: "don't copy a wrong shared credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "e1", Wrong: true}}, kind: Rotate},
		{name: "don't copy a shared credential for another endpoint ID", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "old"}}, kind: Rotate},
		{name: "rotation blocked", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1", Wrong: true}, RotationBlocked: blocked}, kind: Refuse, reason: "RotationLimited"},
		{name: "a blocked rotation still gives a Secret without a credential one", facts: Facts{Endpoints: []futo.Endpoint{ours}, RotationBlocked: blocked}, kind: Rotate},
		{name: "a blocked rotation still keeps a working credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}, RotationBlocked: blocked}, kind: Keep},

		{name: "endpoint replaced, recorded pin", facts: Facts{Endpoints: []futo.Endpoint{ours}, RecordedRepository: "r0"}, kind: Refuse, reason: ReasonEndpointReplaced},
		{name: "endpoint replaced, annotated pin", facts: Facts{Endpoints: []futo.Endpoint{ours}, AnnotatedRepository: "r0", Held: &Credential{EndpointID: "e1"}}, kind: Refuse, reason: ReasonEndpointReplaced},
		{name: "conflicting pins", facts: Facts{Endpoints: []futo.Endpoint{ours}, AnnotatedRepository: "r1", RecordedRepository: "r0"}, kind: Refuse, reason: ReasonConflictingPins},

		{name: "append-only endpoint with a source", facts: Facts{Endpoints: []futo.Endpoint{worm}, HasSource: true, Held: &Credential{EndpointID: "e3"}}, kind: Refuse, reason: ReasonAppendOnly},
		{name: "append-only endpoint for restores", facts: Facts{Endpoints: []futo.Endpoint{worm}, Held: &Credential{EndpointID: "e3"}}, kind: Keep},
		{name: "append-only endpoint is refused before rotating", facts: Facts{Endpoints: []futo.Endpoint{worm}, HasSource: true}, kind: Refuse, reason: ReasonAppendOnly},

		{name: "pinned repository served elsewhere", facts: Facts{Endpoints: []futo.Endpoint{other}, RecordedRepository: "r2"}, kind: Refuse, reason: ReasonServedElsewhere},
		{name: "pinned needs the attachable list", facts: Facts{RecordedRepository: "r5"}, kind: NeedAttachable},
		{name: "attach pinned", facts: Facts{RecordedRepository: "r5", Attachable: []futo.Repository{{ID: "r5", Name: "renamed"}}}, kind: Attach, repo: "r5"},
		{name: "pinned ignores names", facts: Facts{AnnotatedRepository: "r5", HasSource: true, Attachable: []futo.Repository{{ID: "r6", Name: name}}}, kind: Refuse, reason: ReasonRepositoryNotFound},
		{name: "pinned and missing never creates", facts: Facts{RecordedRepository: "r5", HasSource: true, Attachable: empty, Names: noNames}, kind: Refuse, reason: ReasonRepositoryNotFound},
		{name: "pinned append-only with a source", facts: Facts{RecordedRepository: "r5", HasSource: true, Attachable: []futo.Repository{{ID: "r5", AppendOnly: true}}}, kind: Refuse, reason: ReasonAppendOnly},

		{name: "unpinned needs the attachable list", facts: Facts{HasSource: true}, kind: NeedAttachable},
		{name: "attach by name", facts: Facts{HasSource: true, Attachable: []futo.Repository{{ID: "r7", Name: name}, {ID: "r9", Name: "x"}}}, kind: Attach, repo: "r7"},
		{name: "attach by name for restores", facts: Facts{Attachable: []futo.Repository{{ID: "r7", Name: name}}}, kind: Attach, repo: "r7"},
		{name: "ambiguous names", facts: Facts{HasSource: true, Attachable: []futo.Repository{{ID: "r7", Name: name}, {ID: "r8", Name: name}}}, kind: Refuse, reason: ReasonAmbiguousRepository},
		{name: "append-only by name with a source", facts: Facts{HasSource: true, Attachable: []futo.Repository{{ID: "r7", Name: name, AppendOnly: true}}}, kind: Refuse, reason: ReasonAppendOnly},
		{name: "attach held off", facts: Facts{HasSource: true, CreateHeldOff: true, Attachable: []futo.Repository{{ID: "r7", Name: name}}}, kind: Refuse, reason: ReasonCreatePending},

		{name: "restore-only never creates", facts: Facts{Attachable: unrelated, Names: noNames}, kind: Refuse, reason: ReasonRestoreOnly},
		{name: "create needs all names", facts: Facts{HasSource: true, Attachable: unrelated}, kind: NeedNames},
		{name: "a served repository with the name vetoes create", facts: Facts{HasSource: true, Attachable: unrelated, Names: []string{"something-else", name}}, kind: Refuse, reason: ReasonNameTaken},
		{name: "create held off", facts: Facts{HasSource: true, CreateHeldOff: true, Attachable: empty, Names: noNames}, kind: Refuse, reason: ReasonCreatePending},
		{name: "create", facts: Facts{HasSource: true, Attachable: unrelated, Names: []string{"something-else"}}, kind: Create},
		{name: "another endpoint doesn't stop a create", facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: empty, Names: []string{"laptop"}}, kind: Create},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.facts.Name = name
			got := Decide(tt.facts)
			if got.Kind != tt.kind {
				t.Fatalf("Decide() = %v %+v, want %v", got.Kind, got.Refusal, tt.kind)
			}
			if tt.reason != "" && got.Refusal.Reason != tt.reason {
				t.Errorf("reason = %q, want %q", got.Refusal.Reason, tt.reason)
			}
			if tt.repo != "" && got.RepositoryID != tt.repo {
				t.Errorf("repository = %q, want %q", got.RepositoryID, tt.repo)
			}
		})
	}
}

// TestNeverCreatesWithoutBothListings walks every combination of the boolean facts and checks the invariant
// that a create only follows a complete look at the account.
func TestNeverCreatesWithoutBothListings(t *testing.T) {
	for mask := range 1 << 6 {
		f := Facts{Name: name, HasSource: mask&1 != 0, CreateHeldOff: mask&2 != 0}
		if mask&4 != 0 {
			f.Attachable = empty
		}
		if mask&8 != 0 {
			f.Names = noNames
		}
		if mask&16 != 0 {
			f.RecordedRepository = "r1"
		}
		if mask&32 != 0 {
			f.Endpoints = []futo.Endpoint{other}
		}
		got := Decide(f)
		if got.Kind != Create {
			continue
		}
		if f.Attachable == nil || f.Names == nil || !f.HasSource || f.CreateHeldOff || f.RecordedRepository != "" {
			t.Errorf("Decide(%+v) = Create", f)
		}
	}
}
