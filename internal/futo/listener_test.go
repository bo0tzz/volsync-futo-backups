package futo_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
	"github.com/bo0tzz/volsync-futo-backups/internal/futo/futotest"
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
