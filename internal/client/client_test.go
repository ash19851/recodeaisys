package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return New(ts.URL, "tok-1")
}

func TestSearchSessions(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			t.Errorf("auth = %q", got)
		}
		if r.URL.Path != "/api/v1/sessions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("repo") != "R" || r.URL.Query().Get("q") != "登录" {
			t.Errorf("query = %v", r.URL.Query())
		}
		io.WriteString(w, `{"total":0,"sessions":[]}`)
	})
	v := url.Values{}
	v.Set("repo", "R")
	v.Set("q", "登录")
	raw, err := c.SearchSessions(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	var lr ListResponse
	if err := json.Unmarshal(raw, &lr); err != nil || lr.Total != 0 {
		t.Fatalf("parse: %v %s", err, raw)
	}
}

func TestGetSession(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sessions/12" {
			t.Errorf("path = %q", r.URL.Path)
		}
		io.WriteString(w, `{"session":{"id":12,"agent":"kimi-code"},"messages":[],"git_links":[]}`)
	})
	raw, err := c.GetSession(context.Background(), 12)
	if err != nil {
		t.Fatal(err)
	}
	var d DetailResponse
	if err := json.Unmarshal(raw, &d); err != nil || d.Session.ID != 12 {
		t.Fatalf("parse: %v %s", err, raw)
	}
}

func TestErrorStatus(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"session not found"}`, http.StatusNotFound)
	})
	_, err := c.GetSession(context.Background(), 99)
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, want 404 with body", err)
	}
}

func TestCreateLink(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/sessions/7/links" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["repo_url"] != "git@x:r.git" || body["commit_hash"] != "abc" || body["note"] != "n1" {
			t.Errorf("body = %v", body)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":1}`)
	})
	note := "n1"
	if err := c.CreateLink(context.Background(), 7, "git@x:r.git", "abc", &note); err != nil {
		t.Fatal(err)
	}
	// nil note must be omitted.
	c2 := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "note") {
			t.Errorf("nil note leaked: %s", b)
		}
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"id":2}`)
	})
	if err := c2.CreateLink(context.Background(), 7, "git@x:r.git", "abc", nil); err != nil {
		t.Fatal(err)
	}
}

func TestIngest(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/ingest" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("content-type = %q", ct)
		}
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"external_session_id":"s1"`) {
			t.Errorf("body passthrough broken: %s", b)
		}
		io.WriteString(w, `{"session_id":1,"messages_inserted":2}`)
	})
	resp, err := c.Ingest(context.Background(), []byte(`{"agent":"opencode","external_session_id":"s1","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp), `"messages_inserted":2`) {
		t.Errorf("resp = %s", resp)
	}
}

func TestNewTrimsSlash(t *testing.T) {
	c := New("http://x:1/", "t")
	if c.BaseURL != "http://x:1" {
		t.Fatalf("base = %q", c.BaseURL)
	}
}
