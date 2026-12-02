// Package futo talks to the FUTO Backups standalone container: its API, and the listener that serves restic
// endpoints.
package futo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxResponseBytes = 16 << 20

// CloudBackendID is the ID the standalone gives its FUTO Backups account among its backends.
const CloudBackendID = "d0368cdd-39ae-40e1-91d6-d81815c65c7e"

// Client calls the standalone container's API.
type Client struct {
	// BaseURL is the API's base URL, such as http://futo-backups.futo.svc:22676.
	BaseURL string
	// APIKey is sent as a bearer token.
	APIKey string
	HTTP   *http.Client
}

// Endpoint is a restic endpoint.
type Endpoint struct {
	ID           string
	Name         string
	RepositoryID string
	AppendOnly   bool
}

// Endpoints is the standalone's list of restic endpoints.
type Endpoints struct {
	// Enabled reports whether the standalone serves restic endpoints at all.
	Enabled bool
	// Port is the port the listener bound inside the container, or 0 if it isn't running.
	Port      int
	Endpoints []Endpoint
}

// Repository is a repository in the FUTO Backups account.
type Repository struct {
	ID         string
	Name       string
	AppendOnly bool
	// Offline, from ListRepositories, means the standalone lists the repository from its own database because
	// it couldn't find it in FUTO Backups, so its name may be out of date.
	Offline bool
}

// Credential is an endpoint and its secret, which the standalone returns only once.
type Credential struct {
	Endpoint Endpoint
	Secret   string
}

// StatusError is a response with an unexpected status code.
type StatusError struct {
	Method, Path string
	Code         int
	Message      string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Code, e.Message)
}

// HasStatus reports whether err is a StatusError with code.
func HasStatus(err error, code int) bool {
	var status *StatusError
	return errors.As(err, &status) && status.Code == code
}

// OutcomeUnknown reports whether a call that failed with err may still have taken effect: anything but a 4xx
// answer.
func OutcomeUnknown(err error) bool {
	var status *StatusError
	if errors.As(err, &status) {
		return status.Code < 400 || status.Code >= 500
	}
	return true
}

// RequiresAuthentication reports whether the standalone requires every caller to authenticate.
func (c *Client) RequiresAuthentication(ctx context.Context) (bool, error) {
	var resp struct {
		RequiresAuthentication *bool `json:"requiresAuthentication"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/futo-backups/onboarding", nil, http.StatusOK, &resp); err != nil {
		return false, err
	}
	if resp.RequiresAuthentication == nil {
		return false, missing("requiresAuthentication")
	}
	return *resp.RequiresAuthentication, nil
}

// ListEndpoints lists the standalone's restic endpoints.
func (c *Client) ListEndpoints(ctx context.Context) (*Endpoints, error) {
	var resp struct {
		Enabled   *bool           `json:"enabled"`
		Port      *int            `json:"port"`
		Endpoints *[]endpointJSON `json:"endpoints"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/futo-backups/restic-endpoint", nil, http.StatusOK, &resp); err != nil {
		return nil, err
	}
	if resp.Enabled == nil {
		return nil, missing("enabled")
	}
	if resp.Endpoints == nil {
		return nil, missing("endpoints")
	}
	list := &Endpoints{Enabled: *resp.Enabled, Endpoints: make([]Endpoint, 0, len(*resp.Endpoints))}
	if resp.Port != nil {
		list.Port = *resp.Port
	}
	for i, e := range *resp.Endpoints {
		endpoint, err := e.endpoint()
		if err != nil {
			return nil, fmt.Errorf("endpoints[%d]: %w", i, err)
		}
		list.Endpoints = append(list.Endpoints, endpoint)
	}
	return list, nil
}

// ListAttachableRepositories lists the repositories a new endpoint can serve: all but those this instance
// already serves and its own backups. It fails rather than answer partially.
func (c *Client) ListAttachableRepositories(ctx context.Context) ([]Repository, error) {
	var resp struct {
		Repositories *[]struct {
			ID         *string `json:"id"`
			Name       *string `json:"name"`
			AppendOnly *bool   `json:"appendOnly"`
		} `json:"repositories"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/futo-backups/restic-endpoint/repositories", nil, http.StatusOK, &resp); err != nil {
		return nil, err
	}
	if resp.Repositories == nil {
		return nil, missing("repositories")
	}
	repos := make([]Repository, 0, len(*resp.Repositories))
	for i, r := range *resp.Repositories {
		if r.ID == nil || *r.ID == "" || r.Name == nil || r.AppendOnly == nil {
			return nil, fmt.Errorf("repositories[%d]: %w", i, missing("id, name or appendOnly"))
		}
		repos = append(repos, Repository{ID: *r.ID, Name: *r.Name, AppendOnly: *r.AppendOnly})
	}
	return repos, nil
}

// ListRepositories lists repositories in the account, including those already served by an endpoint, and
// leaves out those on the instance's other backends. When the standalone fails to fetch them from FUTO
// Backups, it leaves them out, and lists those it backs up to from its own database as offline. IDs of
// repositories the instance backs up to are its own, not the account's.
func (c *Client) ListRepositories(ctx context.Context) ([]Repository, error) {
	var resp struct {
		Repositories *[]struct {
			ID       *string `json:"id"`
			Name     *string `json:"name"`
			Worm     *bool   `json:"worm"`
			Backends *struct {
				Primary *struct {
					ID     *string `json:"id"`
					Online *bool   `json:"online"`
				} `json:"primary"`
			} `json:"backends"`
		} `json:"repositories"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/futo-backups/repository", nil, http.StatusOK, &resp); err != nil {
		return nil, err
	}
	if resp.Repositories == nil {
		return nil, missing("repositories")
	}
	repos := make([]Repository, 0, len(*resp.Repositories))
	for i, r := range *resp.Repositories {
		if r.ID == nil || *r.ID == "" || r.Name == nil || r.Worm == nil || r.Backends == nil || r.Backends.Primary == nil || r.Backends.Primary.ID == nil || r.Backends.Primary.Online == nil {
			return nil, fmt.Errorf("repositories[%d]: %w", i, missing("id, name, worm, backends.primary.id or backends.primary.online"))
		}
		if *r.Backends.Primary.ID != CloudBackendID {
			continue
		}
		repos = append(repos, Repository{ID: *r.ID, Name: *r.Name, AppendOnly: *r.Worm, Offline: !*r.Backends.Primary.Online})
	}
	return repos, nil
}

// CreateEndpoint creates the endpoint name, serving repositoryID, or a new repository named name if
// repositoryID is empty.
func (c *Client) CreateEndpoint(ctx context.Context, name, repositoryID string) (*Credential, error) {
	req := map[string]any{"name": name, "appendOnly": false}
	if repositoryID != "" {
		req["repositoryId"] = repositoryID
	}
	return c.credential(ctx, "/api/futo-backups/restic-endpoint", req)
}

// RotateSecret replaces the secret of the endpoint id. The old secret stops working at once, even when the
// call fails with 503.
func (c *Client) RotateSecret(ctx context.Context, id string) (*Credential, error) {
	return c.credential(ctx, "/api/futo-backups/restic-endpoint/"+url.PathEscape(id)+"/secret", nil)
}

func (c *Client) credential(ctx context.Context, path string, body any) (*Credential, error) {
	var resp struct {
		Endpoint *endpointJSON `json:"endpoint"`
		Secret   *string       `json:"secret"`
	}
	if err := c.do(ctx, http.MethodPost, path, body, http.StatusCreated, &resp); err != nil {
		return nil, err
	}
	if resp.Endpoint == nil {
		return nil, missing("endpoint")
	}
	if resp.Secret == nil || *resp.Secret == "" {
		return nil, missing("secret")
	}
	endpoint, err := resp.Endpoint.endpoint()
	if err != nil {
		return nil, fmt.Errorf("endpoint: %w", err)
	}
	return &Credential{Endpoint: endpoint, Secret: *resp.Secret}, nil
}

type endpointJSON struct {
	ID           *string `json:"id"`
	Name         *string `json:"name"`
	RepositoryID *string `json:"repositoryId"`
	AppendOnly   *bool   `json:"appendOnly"`
}

func (e endpointJSON) endpoint() (Endpoint, error) {
	if e.ID == nil || *e.ID == "" || e.Name == nil || *e.Name == "" || e.RepositoryID == nil || *e.RepositoryID == "" || e.AppendOnly == nil {
		return Endpoint{}, missing("id, name, repositoryId or appendOnly")
	}
	return Endpoint{ID: *e.ID, Name: *e.Name, RepositoryID: *e.RepositoryID, AppendOnly: *e.AppendOnly}, nil
}

func missing(fields string) error {
	return fmt.Errorf("response is missing %s", fields)
}

func (c *Client) do(ctx context.Context, method, path string, body any, want int, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s %s: reading response: %w", method, path, err)
	}
	if resp.StatusCode != want {
		return &StatusError{Method: method, Path: path, Code: resp.StatusCode, Message: errorMessage(data)}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decoding response: %w", method, path, err)
	}
	return nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func errorMessage(data []byte) string {
	var resp struct {
		Message any `json:"message"`
	}
	if json.Unmarshal(data, &resp) == nil && resp.Message != nil {
		return fmt.Sprint(resp.Message)
	}
	return strings.TrimSpace(string(data[:min(len(data), 512)]))
}
