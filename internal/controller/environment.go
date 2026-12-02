package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bo0tzz/volsync-futo-backups/internal/discover"
	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

const (
	passwordKey = "password"
	apiKeyKey   = "api-key"

	readyCacheFor = 10 * time.Second
	readyTimeout  = 5 * time.Second
)

// Environment checks the operator's configuration and the standalone.
type Environment struct {
	Reader         client.Reader
	Namespace      string
	PasswordSecret string
	APIKeySecret   string
	Service        string
	APIURL         string
	ResticURL      string
	HTTP           *http.Client

	mu        sync.Mutex
	checkedAt time.Time
	lastErr   error
}

// env is a usable configuration and standalone.
type env struct {
	password  string
	client    *futo.Client
	listener  *futo.Listener
	endpoints *futo.Endpoints
}

// Check loads the configuration and checks that the standalone is usable. The endpoints it returns are the
// first listing of the lookup.
func (e *Environment) Check(ctx context.Context) (*env, error) {
	password, err := e.secretValue(ctx, e.PasswordSecret, passwordKey)
	if err != nil {
		return nil, err
	}
	if password != strings.TrimSpace(password) {
		return nil, fmt.Errorf("the repository password in secret %s has leading or trailing whitespace, which restic keeps in RESTIC_PASSWORD but trims from password files", e.PasswordSecret)
	}
	apiKey, err := e.secretValue(ctx, e.APIKeySecret, apiKeyKey)
	if err != nil {
		return nil, err
	}
	apiKey = strings.TrimSpace(apiKey)

	var svc *corev1.Service
	if e.APIURL == "" || e.ResticURL == "" {
		svc = &corev1.Service{}
		if err := e.Reader.Get(ctx, types.NamespacedName{Namespace: e.Namespace, Name: e.Service}, svc); err != nil {
			return nil, fmt.Errorf("getting the standalone's service: %w", err)
		}
	}
	apiURL := e.APIURL
	if apiURL == "" {
		if apiURL, err = discover.APIURL(svc); err != nil {
			return nil, err
		}
	}
	c := &futo.Client{BaseURL: apiURL, APIKey: apiKey, HTTP: e.HTTP}
	required, err := c.RequiresAuthentication(ctx)
	if err != nil {
		return nil, fmt.Errorf("checking the standalone at %s: %w", apiURL, err)
	}
	if !required {
		return nil, errors.New("the standalone doesn't require authentication, so the account its API calls reach isn't bound to the API key")
	}
	endpoints, err := c.ListEndpoints(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing restic endpoints: %w", err)
	}
	if !endpoints.Enabled {
		return nil, errors.New("restic endpoints aren't enabled on the standalone")
	}
	if endpoints.Port == 0 {
		return nil, errors.New("the standalone's restic endpoint listener isn't running")
	}

	repository := e.ResticURL
	if repository == "" {
		if repository, err = discover.ResticRepository(svc, endpoints.Port); err != nil {
			return nil, err
		}
	}
	listener, err := futo.ListenerFromRepository(repository, e.HTTP)
	if err != nil {
		return nil, fmt.Errorf("restic URL %q: %w", repository, err)
	}
	if err := listener.CheckRealm(ctx); err != nil {
		return nil, err
	}
	return &env{password: password, client: c, listener: listener, endpoints: endpoints}, nil
}

func (e *Environment) secretValue(ctx context.Context, name, key string) (string, error) {
	var secret corev1.Secret
	if err := e.Reader.Get(ctx, types.NamespacedName{Namespace: e.Namespace, Name: name}, &secret); err != nil {
		return "", fmt.Errorf("getting secret %s: %w", name, err)
	}
	value := string(secret.Data[key])
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("secret %s has no %s", name, key)
	}
	return value, nil
}

// Ready is a readiness check: it fails while the configuration or the standalone isn't usable.
func (e *Environment) Ready(req *http.Request) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if time.Since(e.checkedAt) < readyCacheFor {
		return e.lastErr
	}
	ctx, cancel := context.WithTimeout(req.Context(), readyTimeout)
	defer cancel()
	_, err := e.Check(ctx)
	log := ctrl.Log.WithName("readiness")
	switch {
	case err != nil && (e.lastErr == nil || err.Error() != e.lastErr.Error()):
		log.Info("not ready", "reason", err.Error())
	case err == nil && e.lastErr != nil:
		log.Info("ready")
	}
	e.lastErr, e.checkedAt = err, time.Now()
	return err
}
