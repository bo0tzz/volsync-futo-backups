package decide

import (
	"testing"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

const name = "c_ns_s"

var (
	ours    = futo.Endpoint{ID: "e1", Name: name, RepositoryID: "r1"}
	other   = futo.Endpoint{ID: "e2", Name: "laptop", RepositoryID: "r2"}
	worm    = futo.Endpoint{ID: "e3", Name: name, RepositoryID: "r3", AppendOnly: true}
	limited = &Refusal{Reason: "RotationLimited", Message: "rotated less than an hour ago"}
	stopped = &Refusal{Reason: "RotationStopped", Message: "the last rotation didn't help"}

	empty     = []futo.Repository{}
	unrelated = []futo.Repository{{ID: "r9", Name: "something-else"}}
	attach7   = []futo.Repository{{ID: "r7", Name: name}, {ID: "r9", Name: "x"}}
	// all7 is the account as listed, with laptop's repository, r7 and an unrelated one.
	all7 = []futo.Repository{{ID: "r2", Name: "laptop"}, {ID: "r7", Name: name}, {ID: "r9", Name: "x"}}
)

func TestDecide(t *testing.T) {
	tests := []struct {
		name  string
		facts Facts
		// unlisted leaves the lists after All unfetched; otherwise a fetched All comes with the same lists again.
		unlisted bool
		kind     Kind
		reason   string
		repo     string
	}{
		{name: "keep the held credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}}, kind: Keep},
		{name: "keep a credential with the right pin", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}, RecordedRepository: "r1", AnnotatedRepository: "r1"}, kind: Keep},
		{name: "rotate a wrong credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1", Wrong: true}}, kind: Rotate},
		{name: "rotate a credential for a replaced endpoint ID", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "old"}}, kind: Rotate},
		{name: "rotate without a credential", facts: Facts{Endpoints: []futo.Endpoint{ours}}, kind: Rotate},
		{name: "copy a shared credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "e1", Secret: "s"}}, kind: Copy},
		{name: "copy rather than rotate away from a wrong credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1", Wrong: true}, Shared: &Credential{EndpointID: "e1", Secret: "s"}}, kind: Copy},
		{name: "don't copy a wrong shared credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "e1", Wrong: true}}, kind: Rotate},
		{name: "don't copy a shared credential for another endpoint ID", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "old"}}, kind: Rotate},

		{name: "limited: no rotation away from a wrong credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1", Wrong: true}, RotationLimited: limited}, kind: Refuse, reason: "RotationLimited"},
		{name: "limited: no rotation for a Secret without a credential", facts: Facts{Endpoints: []futo.Endpoint{ours}, RotationLimited: limited}, kind: Refuse, reason: "RotationLimited"},
		{name: "limited: no rotation away from an old endpoint ID", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "old"}, RotationLimited: limited}, kind: Refuse, reason: "RotationLimited"},
		{name: "limited: a working credential is kept", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}, RotationLimited: limited}, kind: Keep},
		{name: "limited: a shared credential is copied", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "e1", Secret: "s"}, RotationLimited: limited}, kind: Copy},
		{name: "stopped: no rotation at all", facts: Facts{Endpoints: []futo.Endpoint{ours}, RotationStopped: stopped}, kind: Refuse, reason: "RotationStopped"},
		{name: "stopped: no rotation away from an old endpoint ID", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "old"}, RotationStopped: stopped}, kind: Refuse, reason: "RotationStopped"},
		{name: "stopped: a working credential is kept", facts: Facts{Endpoints: []futo.Endpoint{ours}, Held: &Credential{EndpointID: "e1"}, RotationStopped: stopped}, kind: Keep},
		{name: "stopped: a shared credential is copied", facts: Facts{Endpoints: []futo.Endpoint{ours}, Shared: &Credential{EndpointID: "e1", Secret: "s"}, RotationStopped: stopped}, kind: Copy},

		{name: "endpoint replaced, recorded pin", facts: Facts{Endpoints: []futo.Endpoint{ours}, RecordedRepository: "r0"}, kind: Refuse, reason: ReasonEndpointReplaced},
		{name: "endpoint replaced, annotated pin", facts: Facts{Endpoints: []futo.Endpoint{ours}, AnnotatedRepository: "r0", Held: &Credential{EndpointID: "e1"}}, kind: Refuse, reason: ReasonEndpointReplaced},
		{name: "conflicting pins", facts: Facts{Endpoints: []futo.Endpoint{ours}, AnnotatedRepository: "r1", RecordedRepository: "r0"}, kind: Refuse, reason: ReasonConflictingPins},

		{name: "append-only endpoint with a source", facts: Facts{Endpoints: []futo.Endpoint{worm}, HasSource: true, Held: &Credential{EndpointID: "e3"}}, kind: Refuse, reason: ReasonAppendOnly},
		{name: "append-only endpoint for restores", facts: Facts{Endpoints: []futo.Endpoint{worm}, Held: &Credential{EndpointID: "e3"}}, kind: Keep},
		{name: "append-only endpoint is refused before rotating", facts: Facts{Endpoints: []futo.Endpoint{worm}, HasSource: true}, kind: Refuse, reason: ReasonAppendOnly},

		{name: "pinned repository served elsewhere", facts: Facts{Endpoints: []futo.Endpoint{other}, RecordedRepository: "r2"}, kind: Refuse, reason: ReasonServedElsewhere},
		{name: "pinned needs the attachable list", facts: Facts{RecordedRepository: "r5"}, kind: NeedAttachable},
		{name: "attach pinned without the full list", facts: Facts{RecordedRepository: "r5", Attachable: []futo.Repository{{ID: "r5", Name: "renamed"}}}, kind: Attach, repo: "r5"},
		{name: "pinned ignores names", facts: Facts{AnnotatedRepository: "r5", HasSource: true, Attachable: []futo.Repository{{ID: "r6", Name: name}}}, kind: Refuse, reason: ReasonRepositoryNotFound},
		{name: "pinned and missing never creates", facts: Facts{RecordedRepository: "r5", HasSource: true, Attachable: empty, All: empty}, kind: Refuse, reason: ReasonRepositoryNotFound},
		{name: "pinned append-only with a source", facts: Facts{RecordedRepository: "r5", HasSource: true, Attachable: []futo.Repository{{ID: "r5", AppendOnly: true}}}, kind: Refuse, reason: ReasonAppendOnly},
		{name: "pinned attach held off", facts: Facts{RecordedRepository: "r5", CreateHeldOff: true, Attachable: []futo.Repository{{ID: "r5"}}}, kind: Refuse, reason: ReasonCreatePending},
		{name: "pinned attach isn't held off at startup", facts: Facts{RecordedRepository: "r5", NewRepositoriesHeldOff: true, Attachable: []futo.Repository{{ID: "r5"}}}, kind: Attach, repo: "r5"},

		{name: "unpinned needs the attachable list", facts: Facts{HasSource: true}, kind: NeedAttachable},
		{name: "attach by name needs the full list", facts: Facts{HasSource: true, Attachable: attach7}, kind: NeedAll},
		{name: "attach by name", facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: attach7, All: all7}, kind: Attach, repo: "r7"},
		{name: "attach by name for restores", facts: Facts{Attachable: attach7, All: all7}, kind: Attach, repo: "r7"},
		{name: "attach by name isn't held off at startup", facts: Facts{HasSource: true, NewRepositoriesHeldOff: true, Attachable: attach7, All: all7}, kind: Attach, repo: "r7"},
		{name: "ambiguous attachable names", facts: Facts{HasSource: true, Attachable: []futo.Repository{{ID: "r7", Name: name}, {ID: "r8", Name: name}}}, kind: Refuse, reason: ReasonAmbiguousRepository},
		{
			name:  "a served repository with the name makes attaching by name ambiguous",
			facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{{ID: "e4", Name: "restore-x", RepositoryID: "r4"}}, Attachable: attach7, All: append([]futo.Repository{{ID: "r4", Name: name}}, all7...)},
			kind:  Refuse, reason: ReasonAmbiguousRepository,
		},
		{name: "append-only by name with a source", facts: Facts{HasSource: true, Attachable: []futo.Repository{{ID: "r7", Name: name, AppendOnly: true}}, All: []futo.Repository{{ID: "r7", Name: name}}}, kind: Refuse, reason: ReasonAppendOnly},
		{name: "attach held off", facts: Facts{HasSource: true, CreateHeldOff: true, Attachable: attach7, All: all7}, kind: Refuse, reason: ReasonCreatePending},

		{name: "restore-only never creates", facts: Facts{Attachable: unrelated, All: unrelated}, kind: Refuse, reason: ReasonRestoreOnly},
		{name: "create needs the full list", facts: Facts{HasSource: true, Attachable: unrelated}, kind: NeedAll},
		{name: "a served repository with the name vetoes create", facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: unrelated, All: append([]futo.Repository{{ID: "r2", Name: name}}, unrelated...)}, kind: Refuse, reason: ReasonNameTaken},
		{
			name:  "a listing with nothing from FUTO Backups can't show the name is free while endpoints exist",
			facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: empty, All: empty},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name:  "a repository both served and backed up to is listed under the instance's own ID",
			facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: unrelated, All: append([]futo.Repository{{ID: "local-2", Name: "laptop"}}, unrelated...)},
			kind:  Create,
		},
		{
			name:  "a repository both served and backed up to still vetoes its name",
			facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: unrelated, All: append([]futo.Repository{{ID: "local-2", Name: name}}, unrelated...)},
			kind:  Refuse, reason: ReasonNameTaken,
		},
		{
			name:  "an offline repository means the cloud didn't answer, so attaching by name is refused",
			facts: Facts{HasSource: true, Attachable: attach7, All: []futo.Repository{{ID: "l1", Name: "own", Offline: true}, {ID: "r7", Name: name}}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name:  "an offline repository means the cloud didn't answer, so creating is refused",
			facts: Facts{HasSource: true, Attachable: empty, All: []futo.Repository{{ID: "l1", Name: "own", Offline: true}}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name:  "a listing without the attachable repository can't show it's the only one with the name",
			facts: Facts{HasSource: true, Attachable: attach7, All: []futo.Repository{{ID: "l1", Name: name}}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{name: "an empty listing is complete when nothing is attachable or served", facts: Facts{HasSource: true, Attachable: empty, All: empty}, kind: Create},
		{name: "the attachable repositories are listed again after the full list", facts: Facts{HasSource: true, Attachable: unrelated, All: unrelated}, unlisted: true, kind: NeedAttachableAfter},
		{name: "the attachable repositories are listed again before the endpoints", facts: Facts{HasSource: true, Attachable: unrelated, All: unrelated, EndpointsAfter: []futo.Endpoint{}}, unlisted: true, kind: NeedAttachableAfter},
		{name: "the endpoints are listed again last", facts: Facts{HasSource: true, Attachable: unrelated, All: unrelated, AttachableAfter: unrelated}, unlisted: true, kind: NeedEndpointsAfter},
		{
			name:  "a backup registration removed during the lookup makes its repository attachable",
			facts: Facts{HasSource: true, Attachable: empty, All: empty, AttachableAfter: []futo.Repository{{ID: "r5", Name: name}}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name:  "an attachable repository renamed during the lookup",
			facts: Facts{HasSource: true, Attachable: attach7, All: all7, AttachableAfter: []futo.Repository{{ID: "r7", Name: "renamed"}, {ID: "r9", Name: "x"}}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name:  "an endpoint attached during the lookup hides its repository from the attachable list",
			facts: Facts{HasSource: true, Attachable: empty, All: empty, EndpointsAfter: []futo.Endpoint{{ID: "e4", Name: "restore-x", RepositoryID: "r4"}}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name:  "an endpoint deleted during the lookup",
			facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: empty, All: []futo.Repository{{ID: "r2", Name: "laptop"}}, EndpointsAfter: []futo.Endpoint{}},
			kind:  Refuse, reason: ReasonIncompleteListing,
		},
		{
			name: "a candidate renamed between the listings leaves a served repository as the only match",
			facts: Facts{
				HasSource: true, Endpoints: []futo.Endpoint{{ID: "e4", Name: "restore-x", RepositoryID: "r4"}},
				Attachable: []futo.Repository{{ID: "r7", Name: name}}, All: []futo.Repository{{ID: "r7", Name: "renamed"}, {ID: "r4", Name: name}},
			},
			kind: Refuse, reason: ReasonAmbiguousRepository,
		},
		{name: "create held off", facts: Facts{HasSource: true, CreateHeldOff: true, Attachable: empty, All: empty}, kind: Refuse, reason: ReasonCreatePending},
		{name: "create held off at startup", facts: Facts{HasSource: true, NewRepositoriesHeldOff: true, Attachable: empty, All: empty}, kind: Refuse, reason: ReasonCreatePending},
		{name: "create", facts: Facts{HasSource: true, Attachable: unrelated, All: unrelated}, kind: Create},
		{name: "create alongside another endpoint", facts: Facts{HasSource: true, Endpoints: []futo.Endpoint{other}, Attachable: empty, All: []futo.Repository{{ID: "r2", Name: "laptop"}}}, kind: Create},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.facts.Name = name
			if tt.facts.All != nil && !tt.unlisted {
				if tt.facts.EndpointsAfter == nil {
					tt.facts.EndpointsAfter = append([]futo.Endpoint{}, tt.facts.Endpoints...)
				}
				if tt.facts.AttachableAfter == nil {
					tt.facts.AttachableAfter = append([]futo.Repository{}, tt.facts.Attachable...)
				}
			}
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

// TestNeverCreatesWithoutACompleteLook walks combinations of the facts and checks the invariant that a create
// only follows a complete look at the account.
func TestNeverCreatesWithoutACompleteLook(t *testing.T) {
	creates := 0
	for mask := range 1 << 13 {
		f := Facts{Name: name, HasSource: mask&1 != 0, CreateHeldOff: mask&2 != 0, NewRepositoriesHeldOff: mask&128 != 0}
		if mask&4 != 0 {
			f.Attachable = empty
		}
		if mask&512 != 0 {
			f.Attachable = unrelated
		}
		if mask&8 != 0 {
			f.All = empty
		}
		if mask&16 != 0 {
			f.RecordedRepository = "r1"
		}
		if mask&32 != 0 {
			f.Endpoints = []futo.Endpoint{other}
		}
		if mask&64 != 0 && f.All != nil {
			f.All = append(f.All, futo.Repository{ID: "r2", Name: "laptop"})
		}
		if mask&256 != 0 && f.All != nil {
			f.All = append(f.All, futo.Repository{ID: "l1", Name: "own", Offline: true})
		}
		if mask&1024 != 0 && f.All != nil {
			f.EndpointsAfter = append([]futo.Endpoint{}, f.Endpoints...)
			f.AttachableAfter = append([]futo.Repository{}, f.Attachable...)
		}
		if mask&2048 != 0 && f.All != nil {
			f.EndpointsAfter = []futo.Endpoint{{ID: "e4", Name: "restore-x", RepositoryID: "r4"}}
		}
		if mask&4096 != 0 && f.All != nil {
			f.AttachableAfter = []futo.Repository{{ID: "r5", Name: name}}
		}
		if got := Decide(f); got.Kind == Create {
			creates++
			if !completeLook(f) {
				t.Errorf("Decide(%+v) = Create", f)
			}
		}
	}
	if creates == 0 {
		t.Fatal("no combination creates, so the walk proves nothing")
	}
}

func completeLook(f Facts) bool {
	if f.Attachable == nil || f.All == nil || f.EndpointsAfter == nil || f.AttachableAfter == nil || !f.HasSource || f.CreateHeldOff || f.NewRepositoriesHeldOff || f.RecordedRepository != "" {
		return false
	}
	if len(f.Endpoints) != len(f.EndpointsAfter) {
		return false
	}
	for i := range f.Endpoints {
		if f.Endpoints[i] != f.EndpointsAfter[i] {
			return false
		}
	}
	if len(f.Attachable) != len(f.AttachableAfter) {
		return false
	}
	for i := range f.Attachable {
		if f.Attachable[i] != f.AttachableAfter[i] {
			return false
		}
	}
	ids := map[string]bool{}
	for _, r := range f.All {
		if r.Offline {
			return false
		}
		ids[r.ID] = true
	}
	if len(f.All) == 0 && (len(f.Endpoints) > 0 || len(f.Attachable) > 0) {
		return false
	}
	for _, r := range f.Attachable {
		if !ids[r.ID] {
			return false
		}
	}
	return true
}
