package futo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Probe is what the listener answered for a credential.
type Probe int

const (
	// ProbeUnknown is any answer that says nothing about the credential, including no answer.
	ProbeUnknown Probe = iota
	// ProbeWorks means the credential works and the repository is initialised.
	ProbeWorks
	// ProbeUninitialized means the credential works and the repository has no config yet.
	ProbeUninitialized
	// ProbeRepositoryGone means the credential works but the repository no longer exists in the account.
	ProbeRepositoryGone
	// ProbeRejected means the listener rejected the credential. On its own it doesn't prove the credential is
	// wrong: the listener rejects everything until it has loaded its endpoints.
	ProbeRejected
)

func (p Probe) String() string {
	switch p {
	case ProbeWorks:
		return "works"
	case ProbeUninitialized:
		return "uninitialized"
	case ProbeRepositoryGone:
		return "repository gone"
	case ProbeRejected:
		return "rejected"
	default:
		return "unknown"
	}
}

// Listener is the standalone's restic endpoint listener.
type Listener struct {
	// URL is the listener's base URL, such as http://futo-backups.futo.svc:22677/.
	URL  string
	HTTP *http.Client
}

// ResticRepository returns the RESTIC_REPOSITORY value for the listener.
func (l *Listener) ResticRepository() string {
	return "rest:" + l.URL
}

// ListenerFromRepository returns the listener of a RESTIC_REPOSITORY value, which must be a rest: URL over
// HTTP or HTTPS without a user or password.
func ListenerFromRepository(repository string, client *http.Client) (*Listener, error) {
	raw, ok := strings.CutPrefix(repository, "rest:")
	if !ok {
		return nil, errors.New("must start with rest: and a URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("must be rest:http:// or rest:https://")
	}
	if u.User != nil {
		return nil, fmt.Errorf("may not contain a user or password")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("must have a host")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("may not have a query or fragment")
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return &Listener{URL: u.String(), HTTP: client}, nil
}

// CheckRealm checks that the URL leads to a restic endpoint listener, which rejects a request without
// credentials with the restic realm.
func (l *Listener) CheckRealm(ctx context.Context) error {
	resp, err := l.get(ctx, "", "", "")
	if err != nil {
		return err
	}
	defer drain(resp)
	if resp.StatusCode != http.StatusUnauthorized || !hasResticRealm(resp) {
		return fmt.Errorf("%s answered %d without the restic realm; it isn't a restic endpoint listener", l.URL, resp.StatusCode)
	}
	return nil
}

// Probe asks the listener for the repository's config with the endpoint's credential.
func (l *Listener) Probe(ctx context.Context, name, secret string) (Probe, error) {
	resp, err := l.get(ctx, "config", name, secret)
	if err != nil {
		return ProbeUnknown, err
	}
	defer drain(resp)
	switch {
	case resp.StatusCode == http.StatusOK:
		return ProbeWorks, nil
	case resp.StatusCode == http.StatusNotFound:
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if err != nil {
			return ProbeUnknown, fmt.Errorf("GET config: reading response: %w", err)
		}
		if strings.Contains(string(body), "no such repository") {
			return ProbeRepositoryGone, nil
		}
		return ProbeUninitialized, nil
	case resp.StatusCode == http.StatusUnauthorized && hasResticRealm(resp):
		return ProbeRejected, nil
	default:
		return ProbeUnknown, fmt.Errorf("GET config: %d", resp.StatusCode)
	}
}

func (l *Listener) get(ctx context.Context, path, name, secret string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.URL+path, nil)
	if err != nil {
		return nil, err
	}
	if name != "" {
		req.SetBasicAuth(name, secret)
	}
	client := l.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	return client.Do(req)
}

func hasResticRealm(resp *http.Response) bool {
	for _, value := range resp.Header.Values("WWW-Authenticate") {
		if strings.HasPrefix(strings.ToLower(value), "basic") && strings.Contains(value, `realm="restic"`) {
			return true
		}
	}
	return false
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
}
