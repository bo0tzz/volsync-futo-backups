package futo_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/futo-org/volsync-futo-backups/internal/futo"
	"github.com/futo-org/volsync-futo-backups/internal/futo/futotest"
)

func TestListenerFromRepository(t *testing.T) {
	valid := map[string]string{
		"rest:http://futo-backups.futo.svc:22677/": "http://futo-backups.futo.svc:22677/",
		"rest:https://restic.example.com":          "https://restic.example.com/",
		"rest:http://host:1/prefix":                "http://host:1/prefix/",
	}
	for in, want := range valid {
		l, err := futo.ListenerFromRepository(in, nil)
		if err != nil {
			t.Errorf("ListenerFromRepository(%q) = %v", in, err)
			continue
		}
		if l.URL != want {
			t.Errorf("ListenerFromRepository(%q).URL = %q, want %q", in, l.URL, want)
		}
		if l.ResticRepository() != "rest:"+want {
			t.Errorf("ResticRepository() = %q", l.ResticRepository())
		}
	}

	invalid := []string{
		"http://host:22677/",
		"rest:ftp://host/",
		"rest:http://name:secret@host:22677/",
		"rest:http://name@host:22677/",
		"rest:http:///path",
		"rest:http://host/?x=1",
		"s3:http://host/bucket",
	}
	for _, in := range invalid {
		if _, err := futo.ListenerFromRepository(in, nil); err == nil {
			t.Errorf("ListenerFromRepository(%q) succeeded", in)
		}
	}
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	server := futotest.NewServer("fbk_key")
	defer server.Close()
	listener, err := futo.ListenerFromRepository(server.ResticRepository(), nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := server.AddRepository(futotest.Repository{Name: "r"})
	secret := server.AddEndpoint("e", repo)

	check := func(name, secret string, want futo.Probe) {
		t.Helper()
		if got, _ := listener.Probe(ctx, name, secret); got != want {
			t.Errorf("Probe(%q) = %v, want %v", name, got, want)
		}
	}
	check("e", secret, futo.ProbeUninitialized)
	server.Initialize(repo)
	check("e", secret, futo.ProbeWorks)
	check("e", "wrong", futo.ProbeRejected)
	check("unknown", secret, futo.ProbeRejected)

	server.Set(func(s *futotest.Server) { s.ListenerLoaded = false })
	check("e", secret, futo.ProbeRejected)
	server.Set(func(s *futotest.Server) { s.ListenerLoaded = true })

	server.DeleteRepository(repo)
	check("e", secret, futo.ProbeRepositoryGone)

	if err := listener.CheckRealm(ctx); err != nil {
		t.Errorf("CheckRealm() = %v", err)
	}

	server.Set(func(s *futotest.Server) { s.ListenerRunning = false })
	check("e", secret, futo.ProbeUnknown)
	if err := listener.CheckRealm(ctx); err == nil {
		t.Error("CheckRealm() succeeded without a listener")
	}
}

func TestRotationWithTheListenerOffline(t *testing.T) {
	ctx := context.Background()
	server := futotest.NewServer("fbk_key")
	defer server.Close()
	client := &futo.Client{BaseURL: server.API.URL, APIKey: "fbk_key"}
	listener, err := futo.ListenerFromRepository(server.ResticRepository(), nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := server.AddRepository(futotest.Repository{Name: "r", Initialized: true})
	old := server.AddEndpoint("e", repo)
	id := server.Endpoints()[0].ID

	server.Set(func(s *futotest.Server) { s.ListenerRunning = false })
	if list, err := client.ListEndpoints(ctx); err != nil || list.Port != 0 {
		t.Fatalf("ListEndpoints() without a listener = %+v, %v", list, err)
	}
	if _, err := client.RotateSecret(ctx, id); !futo.HasStatus(err, http.StatusServiceUnavailable) || !futo.OutcomeUnknown(err) {
		t.Fatalf("RotateSecret() without a listener = %v", err)
	}

	server.Set(func(s *futotest.Server) { s.ListenerRunning = true })
	if got, _ := listener.Probe(ctx, "e", old); got != futo.ProbeRejected {
		t.Errorf("the old secret after a saved rotation: %v", got)
	}
	rotated, err := client.RotateSecret(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := listener.Probe(ctx, "e", rotated.Secret); got != futo.ProbeWorks {
		t.Errorf("the secret of a rotation once the listener is back: %v", got)
	}
}

func TestProbeTruncated404(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("no such"))
	}))
	defer server.Close()
	listener, err := futo.ListenerFromRepository("rest:"+server.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := listener.Probe(context.Background(), "e", "s"); got != futo.ProbeUnknown || err == nil {
		t.Errorf("Probe() with a truncated body = %v, %v; want unknown", got, err)
	}
}

func TestProbeUnknown(t *testing.T) {
	ctx := context.Background()
	answers := map[string]http.HandlerFunc{
		"401 without realm": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "access token rejected", http.StatusUnauthorized)
		},
		"503": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "backups unavailable", http.StatusServiceUnavailable)
		},
	}
	for name, handler := range answers {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(handler)
			defer server.Close()
			listener, err := futo.ListenerFromRepository("rest:"+server.URL+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := listener.Probe(ctx, "e", "s"); got != futo.ProbeUnknown {
				t.Errorf("Probe() = %v, want unknown", got)
			}
			if err := listener.CheckRealm(ctx); err == nil {
				t.Error("CheckRealm() succeeded")
			}
		})
	}

	listener, err := futo.ListenerFromRepository("rest:http://127.0.0.1:1/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := listener.Probe(ctx, "e", "s"); got != futo.ProbeUnknown {
		t.Errorf("Probe() without a listener = %v, want unknown", got)
	}
}
