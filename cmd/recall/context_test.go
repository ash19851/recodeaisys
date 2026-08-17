package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"recordaisys/internal/client"
	"recordaisys/internal/config"
)

func ctxSession(id int64, title, agent, task, repo, commit string, msgs []client.TranscribedMessage) contextSession {
	tool := "bash"
	if msgs == nil {
		msgs = []client.TranscribedMessage{
			{Seq: 1, Role: "user", Content: "修复登录页面的 bug"},
			{Seq: 2, Role: "assistant", Content: "我先看一下相关代码"},
			{Seq: 3, Role: "tool_call", ToolName: &tool, Content: `{"cmd":"grep login *.go"}`},
			{Seq: 4, Role: "tool_result", Content: "login.go:42: bug here"},
		}
	}
	return contextSession{
		SessionSummary: client.SessionSummary{
			ID: id, Agent: agent, Title: title, Task: task, RepoURL: repo,
			StartedAt: "2026-01-02T03:04:05Z", UpdatedAt: "2026-01-02T05:06:07Z",
		},
		Commit:   commit,
		Messages: msgs,
	}
}

func TestRenderContextMarkdown(t *testing.T) {
	var b strings.Builder
	renderContextMarkdown(&b, "abc123", []contextSession{
		ctxSession(7, "fix the login bug", "kimi-code", "payment", "x/a/r", "abc123def456", nil),
		ctxSession(9, "", "opencode", "", "", "", []client.TranscribedMessage{
			{Seq: 1, Role: "user", Content: "second session"},
		}),
	})
	out := b.String()

	// Two sections, separated by ---.
	if strings.Count(out, "## Session ") != 2 {
		t.Fatalf("want 2 sections:\n%s", out)
	}
	if !strings.Contains(out, "---") || !strings.Contains(out, "## Session 7 — fix the login bug") {
		t.Errorf("session 7 header wrong:\n%s", out)
	}
	// Untitled session falls back to a placeholder; empty repo/commit/task
	// simply drop from the meta line.
	if !strings.Contains(out, "## Session 9 — (no title)") || !strings.Contains(out, "`opencode` · ") {
		t.Errorf("session 9 header wrong:\n%s", out)
	}
	// Meta line carries agent/task/repo/short commit.
	for _, want := range []string{"`kimi-code`", "task `payment`", "`x/a/r`", "`abc123d`"} {
		if !strings.Contains(out, want) {
			t.Errorf("meta missing %q:\n%s", want, out)
		}
	}
	// Messages with role labels, short single-line ones inline (tool name
	// annotated), multi-line or long ones as blocks.
	for _, want := range []string{
		"**[user]** 修复登录页面的 bug",
		"**[tool_call bash]**",
		"**[tool_result]** login.go:42: bug here",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("message rendering missing %q:\n%s", want, out)
		}
	}
}

func TestRenderContextTruncation(t *testing.T) {
	// Exactly at the limit: untouched.
	atLimit := strings.Repeat("a", truncMaxRunes)
	over := strings.Repeat("a", truncMaxRunes+1500) + "TAIL_MARKER"

	var b strings.Builder
	renderContextMarkdown(&b, "c1", []contextSession{ctxSession(1, "t", "zcode", "", "", "",
		[]client.TranscribedMessage{
			{Seq: 1, Role: "tool_result", Content: atLimit},
			{Seq: 2, Role: "tool_result", Content: over},
			{Seq: 3, Role: "user", Content: atLimit}, // never trimmed
		})})
	out := b.String()

	// Exactly at the limit: untouched (present verbatim); only the
	// over-limit result is trimmed, with the omitted length annotated.
	if !strings.Contains(out, atLimit) {
		t.Errorf("at-limit content must not be trimmed")
	}
	if got := strings.Count(out, "chars omitted"); got != 1 {
		t.Fatalf("only the over-limit result may be trimmed, got %d markers:\n%s", got, out[:300])
	}
	wantOmitted := utf8.RuneCountInString(over) - truncHeadRunes - truncTailRunes
	if !strings.Contains(out, fmt.Sprintf("[... %d chars omitted ...]", wantOmitted)) {
		t.Errorf("omitted length not annotated (want %d):\n%.300s", wantOmitted, out)
	}
	if !strings.Contains(out, "TAIL_MARKER") {
		t.Errorf("tail must survive the cut:\n%.300s", out)
	}
	// user content of the same size stays verbatim.
	if !strings.Contains(out, atLimit) {
		t.Errorf("user message must never be trimmed")
	}
}

func TestRenderContextEmpty(t *testing.T) {
	var b strings.Builder
	renderContextMarkdown(&b, "deadbee", nil)
	if got := b.String(); !strings.Contains(got, "no sessions found for commit deadbee") {
		t.Errorf("empty output = %q", got)
	}
}

// cmdContext forwards --commit/--repo to the sessions endpoint, fetches each
// detail, and renders markdown end to end against a mock server.
func TestCmdContextEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var listQuery string
	detailCalls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/sessions":
			mu.Lock()
			listQuery = r.URL.RawQuery
			mu.Unlock()
			w.Write([]byte(`{"total":1,"sessions":[{"id":7,"agent":"kimi-code","external_session_id":"s","title":"t","cwd":"","repo_url":"x/a/r","task":"","started_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T05:06:07Z","is_final":false,"latest_commit":"abc123def","snippets":null}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/sessions/"):
			mu.Lock()
			detailCalls++
			mu.Unlock()
			w.Write([]byte(`{"session":{"id":7,"agent":"kimi-code","external_session_id":"s","title":"t","cwd":"","repo_url":"x/a/r","task":"","started_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T05:06:07Z","is_final":false},
				"messages":[{"seq":1,"role":"user","content":"hello context"}],
				"git_links":[{"id":1,"repo_url":"x/a/r","commit_hash":"abc123def","note":null,"created_by":"auto","created_at":"2026-01-02T05:06:07Z"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)
	if err := config.SaveConfig(&config.Config{Server: ts.URL, Token: "rk_t"}); err != nil {
		t.Fatal(err)
	}

	if err := cmdContext([]string{"--commit", "abc123", "--repo", "git@x:a/r.git"}); err != nil {
		t.Fatal(err)
	}
	q, err := url.ParseQuery(listQuery)
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("commit") != "abc123" || q.Get("repo") != "git@x:a/r.git" {
		t.Errorf("forwarded query = %q", listQuery)
	}
	if detailCalls != 1 {
		t.Errorf("detail calls = %d, want 1", detailCalls)
	}

	// --commit is required.
	if err := cmdContext([]string{"--repo", "x"}); err == nil {
		t.Error("missing --commit must error")
	}
}
