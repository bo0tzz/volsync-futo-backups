package futo_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/futo-org/volsync-futo-backups/internal/futo"
	"github.com/futo-org/volsync-futo-backups/internal/futo/futotest"
)

func newClient(t *testing.T) (*futo.Client, *futotest.Server) {
	t.Helper()
	server := futotest.NewServer("fbk_key")
	t.Cleanup(server.Close)
	return &futo.Client{BaseURL: server.API.URL, APIKey: "fbk_key"}, server
}

func TestCreateListRotate(t *testing.T) {
	ctx := context.Background()
	client, server := newClient(t)

	created, err := client.CreateEndpoint(ctx, "c_ns_s", "")
	if err != nil {
		t.Fatal(err)
	}
	if created.Secret == "" || created.Endpoint.Name != "c_ns_s" || created.Endpoint.RepositoryID == "" {
		t.Fatalf("unexpected credential %+v", created)
	}

	list, err := client.ListEndpoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !list.Enabled || list.Port == 0 || len(list.Endpoints) != 1 || list.Endpoints[0] != created.Endpoint {
		t.Fatalf("unexpected list %+v", list)
	}

	rotated, err := client.RotateSecret(ctx, created.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Secret == created.Secret || rotated.Endpoint != created.Endpoint {
		t.Fatalf("unexpected rotation %+v", rotated)
	}

	listener, err := futo.ListenerFromRepository(server.ResticRepository(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if probe, err := listener.Probe(ctx, "c_ns_s", created.Secret); probe != futo.ProbeRejected {
		t.Errorf("old secret: %v, %v", probe, err)
	}
	if probe, err := listener.Probe(ctx, "c_ns_s", rotated.Secret); probe != futo.ProbeUninitialized {
		t.Errorf("new secret: %v, %v", probe, err)
	}
}

func TestCreateConflicts(t *testing.T) {
	ctx := context.Background()
	client, server := newClient(t)
	repo := server.AddRepository(futotest.Repository{Name: "r"})
	server.AddEndpoint("other", repo)

	if _, err := client.CreateEndpoint(ctx, "other", ""); !futo.HasStatus(err, http.StatusConflict) {
		t.Errorf("duplicate name: %v", err)
	}
	if _, err := client.CreateEndpoint(ctx, "mine", repo); !futo.HasStatus(err, http.StatusConflict) {
		t.Errorf("served repository: %v", err)
	}
	if _, err := client.CreateEndpoint(ctx, "mine", "missing"); !futo.HasStatus(err, http.StatusNotFound) {
		t.Errorf("missing repository: %v", err)
	}
}

func TestRepositoryListings(t *testing.T) {
	ctx := context.Background()
	client, server := newClient(t)
	served := server.AddRepository(futotest.Repository{Name: "served"})
	server.AddEndpoint("served", served)
	free := server.AddRepository(futotest.Repository{Name: "free", AppendOnly: true})
	server.AddRepository(futotest.Repository{Name: "own", InstanceBackup: true})
	local := server.AddRepository(futotest.Repository{Name: "local", OtherBackend: true})

	attachable, err := client.ListAttachableRepositories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(attachable) != 1 || attachable[0] != (futo.Repository{ID: free, Name: "free", AppendOnly: true}) {
		t.Errorf("attachable = %+v", attachable)
	}

	all, err := client.ListRepositories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || !slices.Contains(all, futo.Repository{ID: served, Name: "served"}) || !slices.Contains(all, futo.Repository{ID: free, Name: "free", AppendOnly: true}) {
		t.Errorf("all = %+v", all)
	}
	if slices.ContainsFunc(all, func(r futo.Repository) bool { return r.ID == local }) {
		t.Errorf("all = %+v includes a repository on another backend", all)
	}
	if _, err := client.CreateEndpoint(ctx, "local", local); !futo.HasStatus(err, http.StatusNotFound) {
		t.Errorf("attaching a repository on another backend: %v", err)
	}

	server.Set(func(s *futotest.Server) { s.CloudDown = true })
	if _, err := client.ListAttachableRepositories(ctx); !futo.HasStatus(err, http.StatusBadGateway) {
		t.Errorf("attachable with the cloud down: %v", err)
	}
	if all, err := client.ListRepositories(ctx); err != nil || len(all) != 1 || all[0].Name != "own" || !all[0].Offline {
		t.Errorf("all with the cloud down = %+v, %v; the standalone leaves out what it can't fetch", all, err)
	}
}

func TestAuthentication(t *testing.T) {
	ctx := context.Background()
	client, server := newClient(t)

	required, err := client.RequiresAuthentication(ctx)
	if err != nil || !required {
		t.Errorf("RequiresAuthentication() = %v, %v", required, err)
	}

	wrong := &futo.Client{BaseURL: server.API.URL, APIKey: "fbk_wrong"}
	if _, err := wrong.ListEndpoints(ctx); !futo.HasStatus(err, http.StatusUnauthorized) {
		t.Errorf("wrong key: %v", err)
	}
}

func TestStrictDecoding(t *testing.T) {
	ctx := context.Background()
	client, server := newClient(t)
	server.Set(func(s *futotest.Server) {
		s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"enabled":true,"endpoints":[{"id":"x","name":"n"}]}`))
			return true
		}
	})
	if _, err := client.ListEndpoints(ctx); err == nil {
		t.Error("an endpoint without repositoryId decoded")
	}

	server.Set(func(s *futotest.Server) {
		s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"repositories":[{"id":"x","name":"n","worm":false,"backends":{"primary":{"online":true}}}]}`))
			return true
		}
	})
	if _, err := client.ListRepositories(ctx); err == nil {
		t.Error("a repository without backends.primary.id decoded")
	}
}

func TestOutcomeUnknown(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{&futo.StatusError{Code: http.StatusConflict}, false},
		{&futo.StatusError{Code: http.StatusBadRequest}, false},
		{&futo.StatusError{Code: http.StatusBadGateway}, true},
		{&futo.StatusError{Code: http.StatusServiceUnavailable}, true},
		{context.DeadlineExceeded, true},
		{errors.New("connection reset"), true},
	}
	for _, tt := range tests {
		if got := futo.OutcomeUnknown(tt.err); got != tt.want {
			t.Errorf("OutcomeUnknown(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}
