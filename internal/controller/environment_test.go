package controller

import (
	"context"
	"net/http"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/futo-org/volsync-futo-backups/internal/futo/futotest"
)

func newEnvironment(t *testing.T) (*Environment, *futotest.Server) {
	t.Helper()
	standalone := futotest.NewServer("fbk_key")
	t.Cleanup(standalone.Close)
	secret := func(name, key, value string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "operator", Name: name},
			Data:       map[string][]byte{key: []byte(value)},
		}
	}
	reader := fake.NewClientBuilder().WithObjects(
		secret("password", passwordKey, "restic password"),
		secret("api-key", apiKeyKey, "fbk_key"),
	).Build()
	return &Environment{
		Reader:         reader,
		Namespace:      "operator",
		PasswordSecret: "password",
		APIKeySecret:   "api-key",
		APIURL:         standalone.API.URL,
		ResticURL:      standalone.ResticRepository(),
		HTTP:           &http.Client{Timeout: 5 * time.Second},
	}, standalone
}

func TestReadyReportsTheLastCheck(t *testing.T) {
	e, standalone := newEnvironment(t)
	if err := e.Ready(nil); err != errNotChecked {
		t.Fatalf("Ready() before the first check = %v, want %v", err, errNotChecked)
	}

	e.check(t.Context())
	if err := e.Ready(nil); err != nil {
		t.Fatalf("Ready() = %v, want nil", err)
	}

	standalone.Set(func(s *futotest.Server) { s.EndpointsEnabled = false })
	e.check(t.Context())
	if err := e.Ready(nil); err == nil {
		t.Fatal("Ready() = nil with restic endpoints disabled")
	}

	standalone.Set(func(s *futotest.Server) { s.EndpointsEnabled = true })
	e.check(t.Context())
	if err := e.Ready(nil); err != nil {
		t.Fatalf("Ready() = %v after the standalone recovered, want nil", err)
	}
}

// blockAPI makes the standalone's API hold every request until the request is cancelled or the test ends, and
// returns a channel that receives when a request is held.
func blockAPI(t *testing.T, standalone *futotest.Server) <-chan struct{} {
	t.Helper()
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	standalone.Set(func(s *futotest.Server) {
		s.Intercept = func(_ http.ResponseWriter, r *http.Request) bool {
			select {
			case held <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return false
		}
	})
	return held
}

func within(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestReadyDoesNotWaitOnTheStandalone(t *testing.T) {
	e, standalone := newEnvironment(t)
	e.check(t.Context())

	held := blockAPI(t, standalone)
	go e.check(t.Context())
	within(t, held, "the check to reach the standalone")

	answered := make(chan error, 1)
	go func() { answered <- e.Ready(nil) }()
	select {
	case err := <-answered:
		if err != nil {
			t.Errorf("Ready() during a slow check = %v, want the last result, nil", err)
		}
	case <-time.After(time.Second):
		t.Error("Ready() waited on the check")
	}
}

func TestCheckIgnoresShutdown(t *testing.T) {
	e, standalone := newEnvironment(t)
	e.check(t.Context())

	held := blockAPI(t, standalone)
	ctx, cancel := context.WithCancel(t.Context())
	checked := make(chan struct{})
	go func() {
		e.check(ctx)
		close(checked)
	}()
	within(t, held, "the check to reach the standalone")
	cancel()
	within(t, checked, "the check to return")
	if err := e.Ready(nil); err != nil {
		t.Errorf("Ready() = %v after a check cut short by shutdown, want the last result, nil", err)
	}
}

func TestStartChecksAtOnceAndStopsOnShutdown(t *testing.T) {
	e, _ := newEnvironment(t)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		if err := e.Start(ctx); err != nil {
			t.Errorf("Start() = %v", err)
		}
		close(stopped)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for e.Ready(nil) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("Ready() = %v after Start, want nil", e.Ready(nil))
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	within(t, stopped, "Start to return")
}
