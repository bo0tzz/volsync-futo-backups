// Package futotest is a fake FUTO Backups standalone container: its restic endpoint API and listener, with
// the behaviour of version 1.30 that the operator depends on.
package futotest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/futo-org/volsync-futo-backups/internal/futo"
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Repository is a repository in the fake account.
type Repository struct {
	ID         string
	Name       string
	AppendOnly bool
	// Initialized is whether the repository has a restic config.
	Initialized bool
	// InstanceBackup marks a repository the instance's own backups use.
	InstanceBackup bool
	// OtherBackend marks a repository on another of the instance's backends, such as a local directory,
	// outside the account.
	OtherBackend bool
}

// Endpoint is a restic endpoint on the fake instance.
type Endpoint struct {
	ID           string
	Name         string
	RepositoryID string
	AppendOnly   bool
	secretHash   [sha256.Size]byte
}

// Server is a fake standalone container.
type Server struct {
	// API serves the standalone's API, and Listener its restic endpoints.
	API, Listener *httptest.Server

	mu sync.Mutex
	// APIKey is the only key the API accepts while RequiresAuthentication is set.
	APIKey                 string
	RequiresAuthentication bool
	// EndpointsEnabled is whether the standalone serves restic endpoints.
	EndpointsEnabled bool
	// ListenerRunning is whether the listener runs. When it doesn't, the API reports no port, the listener
	// drops every connection, and rotations are saved but fail with 503.
	ListenerRunning bool
	// ListenerLoaded is whether the listener has its endpoints; until then it rejects every credential.
	ListenerLoaded bool
	// CloudDown makes calls that need FUTO Backups fail, the way the standalone does when it can't reach it.
	CloudDown bool
	// Intercept, if set, answers API requests it returns true for instead of the fake.
	Intercept func(w http.ResponseWriter, r *http.Request) bool
	// LoseResponses is how many creates and rotations, from the next one on, take effect but answer 504, as
	// if the answer was lost.
	LoseResponses int

	repositories []*Repository
	endpoints    []*Endpoint
	calls        map[string]int
	nextID       int
}

// NewServer starts a fake standalone that is connected, requires authentication with apiKey, and serves
// restic endpoints.
func NewServer(apiKey string) *Server {
	s := &Server{
		APIKey:                 apiKey,
		RequiresAuthentication: true,
		EndpointsEnabled:       true,
		ListenerRunning:        true,
		ListenerLoaded:         true,
		calls:                  map[string]int{},
	}
	s.API = httptest.NewServer(http.HandlerFunc(s.serveAPI))
	s.Listener = httptest.NewServer(http.HandlerFunc(s.serveListener))
	return s
}

// Close shuts the fake down.
func (s *Server) Close() {
	s.API.Close()
	s.Listener.Close()
}

// ResticRepository is the RESTIC_REPOSITORY of the fake's listener.
func (s *Server) ResticRepository() string {
	return "rest:" + s.Listener.URL + "/"
}

// Set changes the fake's settings under its lock.
func (s *Server) Set(change func(s *Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// AddRepository adds a repository to the account and returns its ID.
func (s *Server) AddRepository(repo Repository) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if repo.ID == "" {
		repo.ID = s.newID("repo")
	}
	s.repositories = append(s.repositories, &repo)
	return repo.ID
}

// Repositories returns a copy of the account's repositories.
func (s *Server) Repositories() []Repository {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Repository, 0, len(s.repositories))
	for _, r := range s.repositories {
		out = append(out, *r)
	}
	return out
}

// Endpoints returns a copy of the instance's endpoints.
func (s *Server) Endpoints() []Endpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Endpoint, 0, len(s.endpoints))
	for _, e := range s.endpoints {
		out = append(out, *e)
	}
	return out
}

// RenameRepository renames a repository in the account, as the FUTO Backups web app can.
func (s *Server) RenameRepository(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.repository(id); r != nil {
		r.Name = name
	}
}

// DeleteRepository removes a repository from the account.
func (s *Server) DeleteRepository(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.repositories {
		if r.ID == id {
			s.repositories = append(s.repositories[:i], s.repositories[i+1:]...)
			return
		}
	}
}

// DeleteEndpoint removes an endpoint, as someone could in the web app.
func (s *Server) DeleteEndpoint(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range s.endpoints {
		if e.Name == name {
			s.endpoints = append(s.endpoints[:i], s.endpoints[i+1:]...)
			return
		}
	}
}

// AddEndpoint creates an endpoint for an existing repository, as someone could in the web app, and returns
// its secret.
func (s *Server) AddEndpoint(name, repositoryID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repository(repositoryID)
	if r == nil {
		panic("no repository " + repositoryID)
	}
	secret := newSecret()
	s.endpoints = append(s.endpoints, &Endpoint{
		ID: s.newID("endpoint"), Name: name, RepositoryID: r.ID, AppendOnly: r.AppendOnly, secretHash: sha256.Sum256([]byte(secret)),
	})
	return secret
}

// RotateOutOfBand replaces an endpoint's secret without telling anyone, as someone could in the web app.
func (s *Server) RotateOutOfBand(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.endpointByName(name); e != nil {
		e.secretHash = sha256.Sum256([]byte(newSecret()))
	}
}

// Initialize gives a repository a restic config, as restic init would.
func (s *Server) Initialize(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.repository(id); r != nil {
		r.Initialized = true
	}
}

// Calls returns how often each operation was called: "create", "rotate", "list", "attachable",
// "repositories" and "onboarding".
func (s *Server) Calls(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[op]
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	intercept := s.Intercept
	s.mu.Unlock()
	if intercept != nil && intercept(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	path := strings.TrimSuffix(r.URL.Path, "/")
	if path == "/api/futo-backups/onboarding" && r.Method == http.MethodGet {
		s.calls["onboarding"]++
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "requiresAuthentication": s.RequiresAuthentication})
		return
	}
	if s.RequiresAuthentication && r.Header.Get("Authorization") != "Bearer "+s.APIKey {
		writeError(w, http.StatusUnauthorized, "Log in to FUTO Backups to manage this instance")
		return
	}

	switch {
	case path == "/api/futo-backups/restic-endpoint" && r.Method == http.MethodGet:
		s.calls["list"]++
		s.listEndpoints(w)
	case path == "/api/futo-backups/restic-endpoint/repositories" && r.Method == http.MethodGet:
		s.calls["attachable"]++
		s.listAttachable(w)
	case path == "/api/futo-backups/repository" && r.Method == http.MethodGet:
		s.calls["repositories"]++
		s.listRepositories(w)
	case path == "/api/futo-backups/restic-endpoint" && r.Method == http.MethodPost:
		s.calls["create"]++
		s.create(s.maybeLose(w), r)
	case strings.HasPrefix(path, "/api/futo-backups/restic-endpoint/") && strings.HasSuffix(path, "/secret") && r.Method == http.MethodPost:
		s.calls["rotate"]++
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/futo-backups/restic-endpoint/"), "/secret")
		s.rotate(s.maybeLose(w), id)
	default:
		writeError(w, http.StatusNotFound, "Cannot "+r.Method+" "+r.URL.Path)
	}
}

// maybeLose returns where a create or rotation writes its answer: w, or, while LoseResponses is positive,
// nowhere, after answering 504 on w.
func (s *Server) maybeLose(w http.ResponseWriter) http.ResponseWriter {
	if s.LoseResponses <= 0 {
		return w
	}
	s.LoseResponses--
	writeError(w, http.StatusGatewayTimeout, "upstream request timeout")
	return httptest.NewRecorder()
}

func (s *Server) listEndpoints(w http.ResponseWriter) {
	endpoints := make([]map[string]any, 0, len(s.endpoints))
	for _, e := range s.endpoints {
		endpoints = append(endpoints, endpointJSON(e))
	}
	resp := map[string]any{"enabled": s.EndpointsEnabled, "endpoints": endpoints}
	if s.EndpointsEnabled && s.ListenerRunning {
		resp["port"] = s.listenerPort()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) listAttachable(w http.ResponseWriter) {
	if !s.EndpointsEnabled {
		writeError(w, http.StatusBadRequest, "Restic endpoints are not enabled on this instance")
		return
	}
	if s.CloudDown {
		writeError(w, http.StatusBadGateway, "FUTO Backups could not list your repositories")
		return
	}
	repos := []map[string]any{}
	for _, r := range s.repositories {
		if r.InstanceBackup || r.OtherBackend || s.endpointByRepository(r.ID) != nil {
			continue
		}
		repos = append(repos, map[string]any{
			"id": r.ID, "name": r.Name, "appendOnly": r.AppendOnly, "sizeBytes": 0, "connectionType": "restic", "thisInstance": true,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}

func (s *Server) listRepositories(w http.ResponseWriter) {
	repos := []map[string]any{}
	for _, r := range s.repositories {
		// The standalone logs and leaves out what it can't fetch from FUTO Backups, but lists its own backups
		// from its database.
		if s.CloudDown && !r.InstanceBackup && !r.OtherBackend {
			continue
		}
		backend := map[string]any{"id": futo.CloudBackendID, "type": "yucca", "online": !s.CloudDown}
		if r.OtherBackend {
			backend = map[string]any{"id": "7c0d5a1e-local", "type": "local", "online": true}
		}
		repos = append(repos, map[string]any{
			"id": r.ID, "name": r.Name, "worm": r.AppendOnly, "siteCode": nil, "storageClusterCode": nil,
			"metrics":  map[string]any{"sizeBytes": 0},
			"backends": map[string]any{"primary": backend, "secondary": []any{}},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string `json:"name"`
		AppendOnly   bool   `json:"appendOnly"`
		RepositoryID string `json:"repositoryId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !namePattern.MatchString(req.Name) {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if !s.EndpointsEnabled {
		writeError(w, http.StatusBadRequest, "Restic endpoints are not enabled on this instance")
		return
	}
	if s.endpointByName(req.Name) != nil {
		writeError(w, http.StatusConflict, fmt.Sprintf("An endpoint named %q already exists", req.Name))
		return
	}
	if s.CloudDown {
		writeError(w, http.StatusBadGateway, "FUTO Backups could not create a repository for this endpoint")
		return
	}

	var repo *Repository
	if req.RepositoryID != "" {
		if attached := s.endpointByRepository(req.RepositoryID); attached != nil {
			writeError(w, http.StatusConflict, fmt.Sprintf("This repository is already served by the endpoint %q", attached.Name))
			return
		}
		repo = s.repository(req.RepositoryID)
		if repo == nil || repo.OtherBackend {
			writeError(w, http.StatusNotFound, "Repository not found")
			return
		}
		if repo.InstanceBackup {
			writeError(w, http.StatusBadRequest, "This repository holds the backups of this instance and cannot be served")
			return
		}
	} else {
		repo = &Repository{ID: s.newID("repo"), Name: req.Name, AppendOnly: req.AppendOnly}
		s.repositories = append(s.repositories, repo)
	}

	secret := newSecret()
	endpoint := &Endpoint{
		ID: s.newID("endpoint"), Name: req.Name, RepositoryID: repo.ID, AppendOnly: repo.AppendOnly, secretHash: sha256.Sum256([]byte(secret)),
	}
	s.endpoints = append(s.endpoints, endpoint)
	writeJSON(w, http.StatusCreated, map[string]any{"endpoint": endpointJSON(endpoint), "secret": secret})
}

func (s *Server) rotate(w http.ResponseWriter, id string) {
	var endpoint *Endpoint
	for _, e := range s.endpoints {
		if e.ID == id {
			endpoint = e
		}
	}
	if endpoint == nil {
		writeError(w, http.StatusNotFound, "Restic endpoint not found")
		return
	}
	secret := newSecret()
	endpoint.secretHash = sha256.Sum256([]byte(secret))
	if !s.ListenerRunning {
		writeError(w, http.StatusServiceUnavailable, "The change was saved, but restic endpoints are offline until the listener can be updated")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"endpoint": endpointJSON(endpoint), "secret": secret})
}

func (s *Server) serveListener(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.ListenerRunning {
		panic(http.ErrAbortHandler)
	}
	name, secret, _ := r.BasicAuth()
	endpoint := s.endpointByName(name)
	hash := sha256.Sum256([]byte(secret))
	if !s.ListenerLoaded || endpoint == nil || subtle.ConstantTimeCompare(hash[:], endpoint.secretHash[:]) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="restic"`)
		http.Error(w, "unknown endpoint or wrong secret", http.StatusUnauthorized)
		return
	}
	repo := s.repository(endpoint.RepositoryID)
	if repo == nil {
		http.Error(w, "no such repository", http.StatusNotFound)
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/") {
	case "config":
		if !repo.Initialized {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
		_, _ = w.Write([]byte("config"))
	default:
		writeError(w, http.StatusNotFound, "Not Found")
	}
}

func (s *Server) listenerPort() int {
	u, err := url.Parse(s.Listener.URL)
	if err != nil {
		panic(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		panic(err)
	}
	return port
}

func (s *Server) repository(id string) *Repository {
	for _, r := range s.repositories {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func (s *Server) endpointByName(name string) *Endpoint {
	for _, e := range s.endpoints {
		if e.Name == name {
			return e
		}
	}
	return nil
}

func (s *Server) endpointByRepository(id string) *Endpoint {
	for _, e := range s.endpoints {
		if e.RepositoryID == id {
			return e
		}
	}
	return nil
}

func (s *Server) newID(kind string) string {
	s.nextID++
	return fmt.Sprintf("%08d-0000-4000-8000-%012d", s.nextID, len(kind))
}

func endpointJSON(e *Endpoint) map[string]any {
	return map[string]any{
		"id": e.ID, "name": e.Name, "appendOnly": e.AppendOnly, "repositoryId": e.RepositoryID, "createdAt": "2026-12-02T00:00:00.000Z",
	}
}

func newSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]any{"message": message, "statusCode": code})
}
