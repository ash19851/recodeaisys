package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"recordaisys/internal/client"
	"recordaisys/internal/config"
)

func TestFilterMessages(t *testing.T) {
	msgs := []client.TranscribedMessage{
		{Seq: 1, Role: "user", Content: "u1"},
		{Seq: 2, Role: "assistant", Content: "a1"},
		{Seq: 3, Role: "tool_call", Content: "tc"},
		{Seq: 4, Role: "tool_result", Content: "tr"},
		{Seq: 5, Role: "user", Content: "u2"},
	}

	// No filters: everything kept, order preserved.
	if got := filterMessages(msgs, "", false); len(got) != 5 {
		t.Errorf("no filter: got %d, want 5", len(got))
	}

	// Role whitelist.
	got := filterMessages(msgs, "user,assistant", false)
	if len(got) != 3 || got[0].Role != "user" || got[1].Role != "assistant" || got[2].Role != "user" {
		t.Errorf("role filter: %+v", got)
	}
	// Spaces around commas are trimmed.
	if got := filterMessages(msgs, " user , assistant ", false); len(got) != 3 {
		t.Errorf("role filter with spaces: %+v", got)
	}

	// --no-tools alone.
	got = filterMessages(msgs, "", true)
	if len(got) != 3 || got[0].Seq == 3 {
		t.Errorf("no-tools: %+v", got)
	}
	// Combined: role list wins first, then tools dropped.
	got = filterMessages(msgs, "user,tool_call,tool_result", true)
	if len(got) != 2 || got[0].Role != "user" || got[1].Role != "user" {
		t.Errorf("role+no-tools: %+v", got)
	}
	// Unknown roles simply match nothing.
	if got := filterMessages(msgs, "bogus", false); len(got) != 0 {
		t.Errorf("bogus role: %+v", got)
	}
}

func TestRenderSnippetMarkers(t *testing.T) {
	in := "before \x01needle\x02 after"
	if got, want := renderSnippet(in), "before 「needle」 after"; got != want {
		t.Errorf("renderSnippet = %q, want %q", got, want)
	}
	if got := renderSnippet("plain"); got != "plain" {
		t.Errorf("plain text mangled: %q", got)
	}
}

func TestRenderSessionSeqHeaders(t *testing.T) {
	tool := "bash"
	d := &client.DetailResponse{
		Session: client.SessionSummary{ID: 7, Agent: "kimi-code", Title: "t"},
		Messages: []client.TranscribedMessage{
			{Seq: 1, Role: "user", Content: "hello"},
			{Seq: 2, Role: "tool_call", ToolName: &tool, Content: "cmd"},
		},
	}
	var b bytes.Buffer
	renderSession(&b, d)
	out := b.String()
	if !strings.Contains(out, "[#1 user]") {
		t.Errorf("user header missing seq: %q", out)
	}
	if !strings.Contains(out, "[#2 tool_call bash]") {
		t.Errorf("tool header missing seq/name: %q", out)
	}
}

// --limit/--offset pass through to the sessions endpoint as query params.
func TestCmdSearchPaginationParams(t *testing.T) {
	var mu sync.Mutex
	var gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotQuery = r.URL.RawQuery
		mu.Unlock()
		w.Write([]byte(`{"sessions":[],"total":0}`))
	}))
	defer ts.Close()

	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)
	if err := config.SaveConfig(&config.Config{Server: ts.URL, Token: "rk_t"}); err != nil {
		t.Fatal(err)
	}

	if err := cmdSearch([]string{"--q", "needle", "--limit", "5", "--offset", "10"}); err != nil {
		t.Fatal(err)
	}
	q, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("q") != "needle" || q.Get("limit") != "5" || q.Get("offset") != "10" {
		t.Errorf("query params = %q, want q/limit/offset forwarded", gotQuery)
	}

	// Flags omitted → params omitted.
	if err := cmdSearch([]string{"--q", "needle"}); err != nil {
		t.Fatal(err)
	}
	q, _ = url.ParseQuery(gotQuery)
	if q.Get("limit") != "" || q.Get("offset") != "" {
		t.Errorf("default pagination leaked: %q", gotQuery)
	}
}
