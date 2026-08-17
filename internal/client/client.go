// Package client is a thin HTTP client for the recordaisys server API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to a recordaisys server with a bearer API token.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// New builds a client for the given server base URL and token.
func New(server, token string) *Client {
	return &Client{
		BaseURL: strings.TrimSuffix(server, "/"),
		Token:   token,
		HTTP:    &http.Client{Timeout: 120 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, error) {
	u := c.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &StatusError{Method: method, Path: path, Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	return data, nil
}

// StatusError is a non-2xx API response.
type StatusError struct {
	Method string
	Path   string
	Code   int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: %d: %s", e.Method, e.Path, e.Code, e.Body)
}

// MeResponse is the payload of GET /api/auth/me.
type MeResponse struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	IsAdmin  bool   `json:"is_admin"`
}

// Me verifies the token against GET /api/auth/me.
func (c *Client) Me(ctx context.Context) (*MeResponse, error) {
	raw, err := c.do(ctx, http.MethodGet, "/api/auth/me", nil, nil)
	if err != nil {
		return nil, err
	}
	var me MeResponse
	if err := json.Unmarshal(raw, &me); err != nil {
		return nil, err
	}
	return &me, nil
}

// SearchSessions calls GET /api/v1/sessions and returns the raw JSON body.
func (c *Client) SearchSessions(ctx context.Context, query url.Values) ([]byte, error) {
	return c.do(ctx, http.MethodGet, "/api/v1/sessions", query, nil)
}

// Project is one row of the projects listing.
type Project struct {
	RepoURL      string `json:"repo_url"`
	SessionCount int    `json:"session_count"`
	LastActivity string `json:"last_activity"`
}

// ProjectsResponse is the payload of GET /api/v1/projects.
type ProjectsResponse struct {
	Projects []Project `json:"projects"`
}

// Projects calls GET /api/v1/projects.
func (c *Client) Projects(ctx context.Context) (*ProjectsResponse, error) {
	raw, err := c.do(ctx, http.MethodGet, "/api/v1/projects", nil, nil)
	if err != nil {
		return nil, err
	}
	var res ProjectsResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// GetSession calls GET /api/v1/sessions/{id} and returns the raw JSON body.
func (c *Client) GetSession(ctx context.Context, id int64) ([]byte, error) {
	return c.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", id), nil, nil)
}

// CreateLink calls POST /api/v1/sessions/{id}/links with a manual link.
func (c *Client) CreateLink(ctx context.Context, sessionID int64, repoURL, commitHash string, note *string) error {
	body, err := json.Marshal(struct {
		RepoURL    string  `json:"repo_url"`
		CommitHash string  `json:"commit_hash"`
		Note       *string `json:"note,omitempty"`
	}{repoURL, commitHash, note})
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sessions/%d/links", sessionID), nil, body)
	return err
}

// Ingest posts a pre-built ingest JSON document and returns the response body.
func (c *Client) Ingest(ctx context.Context, body []byte) ([]byte, error) {
	return c.do(ctx, http.MethodPost, "/api/v1/ingest", nil, body)
}

// Prune posts a prune request {before} and returns the response body.
func (c *Client) Prune(ctx context.Context, body []byte) ([]byte, error) {
	return c.do(ctx, http.MethodPost, "/api/v1/prune", nil, body)
}

// ---- response shapes used by the CLI renderers ----

// Snippet is one FTS match excerpt, with \x01/\x02 marking the hit.
type Snippet struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
}

// SessionSummary is one row of the session list.
type SessionSummary struct {
	ID                int64     `json:"id"`
	Agent             string    `json:"agent"`
	ExternalSessionID string    `json:"external_session_id"`
	Title             string    `json:"title"`
	Cwd               string    `json:"cwd"`
	RepoURL           string    `json:"repo_url"`
	Task              string    `json:"task"`
	StartedAt         string `json:"started_at"`
	UpdatedAt         string `json:"updated_at"`
	IsFinal           bool   `json:"is_final"`
	MessageCount      int64  `json:"message_count"`
	LatestCommit      string `json:"latest_commit"`
	Snippets          []Snippet `json:"snippets"`
}

// ListResponse is the payload of GET /api/v1/sessions.
type ListResponse struct {
	Sessions []SessionSummary `json:"sessions"`
	Total    int              `json:"total"`
}

// TranscribedMessage is one message of a session transcript.
type TranscribedMessage struct {
	Seq               int64   `json:"seq"`
	ExternalMessageID *string `json:"external_message_id"`
	Role              string  `json:"role"`
	Content           string  `json:"content"`
	ToolName          *string `json:"tool_name"`
	CreatedAt         string  `json:"created_at"`
}

// GitLink is one repo/commit association of a session.
type GitLink struct {
	ID         int64   `json:"id"`
	RepoURL    string  `json:"repo_url"`
	CommitHash string  `json:"commit_hash"`
	Note       *string `json:"note"`
	CreatedBy  string  `json:"created_by"`
	CreatedAt  string  `json:"created_at"`
}

// DetailResponse is the payload of GET /api/v1/sessions/{id}.
type DetailResponse struct {
	Session  SessionSummary       `json:"session"`
	Messages []TranscribedMessage `json:"messages"`
	GitLinks []GitLink            `json:"git_links"`
}
