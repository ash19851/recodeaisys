package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"recordaisys/internal/auth"
	"recordaisys/internal/store"
)

type testEnv struct {
	ts  *httptest.Server
	st  *store.Store
	au  *auth.Service
	srv *Server
	t   *testing.T
	seq int
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	au, err := auth.NewService(st)
	if err != nil {
		t.Fatalf("auth service: %v", err)
	}
	srv := New(st, au)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{ts: ts, st: st, au: au, srv: srv, t: t}
}

func (e *testEnv) createUser(name, password string, admin bool) *store.User {
	e.t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		e.t.Fatal(err)
	}
	u, err := e.st.CreateUser(name, hash, admin)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *testEnv) getUser(name string) *store.User {
	e.t.Helper()
	u, err := e.st.GetUserByUsername(name)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *testEnv) tokenFor(u *store.User) string {
	e.t.Helper()
	tok, hash, err := auth.GenerateAPIToken()
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.CreateAPIToken(u.ID, "test", hash); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func (e *testEnv) do(method, path, bearer, cookie string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(raw) > 0 {
		json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out
}

func (e *testEnv) loginCookie(username, password string) string {
	e.t.Helper()
	req, _ := json.Marshal(map[string]string{"username": username, "password": password})
	resp, err := e.ts.Client().Post(e.ts.URL+"/api/auth/login", "application/json", bytes.NewReader(req))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 {
		e.t.Fatalf("login %s: status %d", username, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName {
			return auth.CookieName + "=" + c.Value
		}
	}
	e.t.Fatal("no session cookie in login response")
	return ""
}

func (e *testEnv) ingest(bearer string, body map[string]any) (int, map[string]any) {
	return e.do("POST", "/api/v1/ingest", bearer, "", body)
}

func str(v any) string {
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}

func TestIngestAuth(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)

	body := map[string]any{"agent": "kimi-code", "external_session_id": "s1"}
	if code, _ := e.ingest("", body); code != 401 {
		t.Errorf("no token: got %d, want 401", code)
	}
	if code, _ := e.ingest("rk_bogus", body); code != 401 {
		t.Errorf("bad token: got %d, want 401", code)
	}
	tok := e.tokenFor(u)
	if code, _ := e.ingest(tok, body); code != 200 {
		t.Errorf("good token: got %d, want 200", code)
	}
}

func TestIngestIdempotency(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	payload := func() map[string]any {
		return map[string]any{
			"agent": "kimi-code", "external_session_id": "sess-1",
			"title": "t", "cwd": "/w", "repo_url": "git@x:a/r.git",
			"head_commit": "abc123",
			"new_commits": []map[string]any{
				{"repo_url": "git@x:a/r.git", "commit_hash": "def456"},
				{"repo_url": "git@x:a/r.git", "commit_hash": "abc123"},
			},
			"messages": []map[string]any{
				{"seq": 1, "role": "user", "content": "fix the login bug", "created_at": "2026-01-01T00:00:00Z"},
				{"seq": 2, "role": "assistant", "content": "on it"},
			},
		}
	}
	code, res := e.ingest(tok, payload())
	if code != 200 {
		t.Fatalf("first ingest: %d %v", code, res)
	}
	if num(res["messages_inserted"]) != 2 {
		t.Fatalf("first ingest inserted %v, want 2", res["messages_inserted"])
	}
	sid := num(res["session_id"])

	code, res = e.ingest(tok, payload())
	if code != 200 {
		t.Fatalf("second ingest: %d %v", code, res)
	}
	if num(res["messages_inserted"]) != 0 {
		t.Errorf("re-ingest inserted %v, want 0", res["messages_inserted"])
	}
	if num(res["session_id"]) != sid {
		t.Errorf("session id changed on re-ingest")
	}

	code, detail := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", int64(sid)), tok, "", nil)
	if code != 200 {
		t.Fatalf("detail: %d", code)
	}
	msgs := detail["messages"].([]any)
	if len(msgs) != 2 {
		t.Errorf("stored %d messages, want 2", len(msgs))
	}
	links := detail["git_links"].([]any)
	if len(links) != 2 { // head_commit abc123 + new_commit def456 (abc123 dedup)
		t.Errorf("stored %d links, want 2 (head + one new commit)", len(links))
	}
	for _, l := range links {
		lj := l.(map[string]any)
		if str(lj["created_by"]) != "auto" {
			t.Errorf("link created_by = %v, want auto", lj["created_by"])
		}
	}
	if str(detail["session"].(map[string]any)["repo_url"]) != "x/a/r" {
		t.Errorf("session repo_url not stored in normalized form")
	}
}

// An opencode tool part re-sent with evolved content under the same
// external_message_id updates the stored message instead of being dropped
// by the (session_id, seq) conflict; the conflict counter reports
// unresolvable same-seq rewrites that carry no external id.
func TestIngestSeqConflictResolution(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	first := map[string]any{
		"agent": "opencode", "external_session_id": "oc-1",
		"messages": []map[string]any{
			{"seq": 1, "external_message_id": "prt_1", "role": "user", "content": "run the tests"},
			{"seq": 2, "external_message_id": "prt_2", "role": "tool_call", "tool_name": "bash", "content": `{"cmd":"go test"}`},
			{"seq": 3, "role": "assistant", "content": "plain line-based message"},
		},
	}
	code, res := e.ingest(tok, first)
	if code != 200 || num(res["messages_inserted"]) != 3 {
		t.Fatalf("first ingest: %d %v", code, res)
	}
	sid := num(res["session_id"])

	second := map[string]any{
		"agent": "opencode", "external_session_id": "oc-1",
		"messages": []map[string]any{
			{"seq": 1, "external_message_id": "prt_1", "role": "user", "content": "run the tests"},
			{"seq": 2, "external_message_id": "prt_2", "role": "tool_result", "tool_name": "bash", "content": "all tests passed"},
			{"seq": 3, "role": "assistant", "content": "rewritten without an id"},
		},
	}
	code, res = e.ingest(tok, second)
	if code != 200 {
		t.Fatalf("second ingest: %d %v", code, res)
	}
	if num(res["messages_updated"]) != 2 {
		t.Errorf("messages_updated = %v, want 2 (matched by external id)", res["messages_updated"])
	}
	if num(res["messages_conflicted"]) != 1 {
		t.Errorf("messages_conflicted = %v, want 1 (no external id)", res["messages_conflicted"])
	}
	if num(res["messages_inserted"]) != 0 {
		t.Errorf("messages_inserted = %v, want 0", res["messages_inserted"])
	}

	code, detail := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", int64(sid)), tok, "", nil)
	if code != 200 {
		t.Fatalf("detail: %d", code)
	}
	msgs := detail["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("stored %d messages, want 3", len(msgs))
	}
	tool := msgs[1].(map[string]any)
	if tool["role"] != "tool_result" || tool["content"] != "all tests passed" {
		t.Errorf("tool message not updated in place: %v", tool)
	}
	if num(tool["seq"]) != 2 {
		t.Errorf("updated message must keep its seq: %v", tool["seq"])
	}
	// No external id + changed content: the stored row is kept verbatim.
	plain := msgs[2].(map[string]any)
	if plain["content"] != "plain line-based message" {
		t.Errorf("stored row must not be overwritten: %v", plain)
	}
}

// Ingest carries the task label; resends without it keep the stored label
// (no drift), and the list endpoint filters by task within the user.
func TestIngestTaskLabelAndFilter(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	code, res := e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "t1", "task": "refactor-auth",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "start"}},
	})
	if code != 200 {
		t.Fatalf("ingest: %d %v", code, res)
	}
	sid := int64(num(res["session_id"]))

	// Resend without task: label preserved.
	code, _ = e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "t1",
		"messages": []map[string]any{{"seq": 2, "role": "assistant", "content": "go"}},
	})
	if code != 200 {
		t.Fatal(code)
	}
	code, detail := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid), tok, "", nil)
	if code != 200 || str(detail["session"].(map[string]any)["task"]) != "refactor-auth" {
		t.Fatalf("task label not persisted: %d %v", code, detail["session"])
	}

	// Another session, another task, another user with the same task.
	e.ingest(tok, map[string]any{"agent": "opencode", "external_session_id": "t2", "task": "other"})
	u2 := e.createUser("bob", "pw-secret-2", false)
	e.ingest(e.tokenFor(u2), map[string]any{"agent": "zcode", "external_session_id": "t3", "task": "refactor-auth"})

	code, list := e.do("GET", "/api/v1/sessions?task=refactor-auth", tok, "", nil)
	if code != 200 || num(list["total"]) != 1 {
		t.Fatalf("task filter: %d total=%v, want 1 (user-isolated)", code, list["total"])
	}
	got := list["sessions"].([]any)[0].(map[string]any)
	if str(got["task"]) != "refactor-auth" || str(got["external_session_id"]) != "t1" {
		t.Errorf("filtered row wrong: %v", got)
	}
	if code, list := e.do("GET", "/api/v1/sessions?task=missing", tok, "", nil); code != 200 || num(list["total"]) != 0 {
		t.Errorf("no-match task filter: %d %v", code, list["total"])
	}
}

// Repo URLs are normalized on every write path: ingest session repo_url,
// auto links, and manual links all store the canonical form.
func TestRepoURLNormalizedOnWrite(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	code, res := e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "n1",
		"repo_url": "https://GitHub.com/A/R.git/", "head_commit": "abc123",
	})
	if code != 200 {
		t.Fatalf("ingest: %d %v", code, res)
	}
	sid := int64(num(res["session_id"]))

	// Manual link with a different spelling folds to the same canonical form.
	code, link := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok, "",
		map[string]any{"repo_url": "git@github.com:manual/r.git", "commit_hash": "fff000"})
	if code != 201 {
		t.Fatalf("manual link: %d %v", code, link)
	}
	if str(link["repo_url"]) != "github.com/manual/r" {
		t.Errorf("manual link repo_url = %q, want normalized", str(link["repo_url"]))
	}

	_, detail := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid), tok, "", nil)
	sess := detail["session"].(map[string]any)
	if str(sess["repo_url"]) != "github.com/A/R" {
		t.Errorf("session repo_url = %q, want normalized (path case kept)", str(sess["repo_url"]))
	}
	links := detail["git_links"].([]any)
	if len(links) != 2 {
		t.Fatalf("stored %d links, want 2 (auto head + manual)", len(links))
	}
	for _, l := range links {
		if r := str(l.(map[string]any)["repo_url"]); r != "github.com/A/R" && r != "github.com/manual/r" {
			t.Errorf("link repo_url %q not normalized", r)
		}
	}
	// Filter with the raw scp spelling recalls the session.
	if code, list := e.do("GET", "/api/v1/sessions?repo=git@github.com:A/R.git", tok, "", nil); code != 200 || num(list["total"]) != 1 {
		t.Errorf("normalized filter match: %d total=%v", code, list["total"])
	}
}

// GET /api/v1/projects requires auth, is user-isolated, and aggregates
// repo membership from both sessions.repo_url and git_links.
func TestProjectsEndpoint(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	if code, _ := e.do("GET", "/api/v1/projects", "", "", nil); code != 401 {
		t.Errorf("no auth: got %d, want 401", code)
	}

	_, r1 := e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "pr-1", "repo_url": "git@x:a/r.git",
		"head_commit": "aaa111",
		"messages":    []map[string]any{{"seq": 1, "role": "user", "content": "one"}},
	})
	e.ingest(tok, map[string]any{
		"agent": "opencode", "external_session_id": "pr-2", "repo_url": "https://x/a/r",
	})
	// Session whose repo lives only in a manual link.
	_, r3 := e.ingest(tok, map[string]any{"agent": "manual", "external_session_id": "pr-3"})
	e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", int64(num(r3["session_id"]))), tok, "",
		map[string]any{"repo_url": "git@x:only/r.git", "commit_hash": "bbb222"})
	// No repo at all.
	e.ingest(tok, map[string]any{"agent": "manual", "external_session_id": "pr-4"})
	// Another user's project must not leak.
	u2 := e.createUser("bob", "pw-secret-2", false)
	e.ingest(e.tokenFor(u2), map[string]any{"agent": "zcode", "external_session_id": "pr-5", "repo_url": "git@x:other/r.git"})

	code, res := e.do("GET", "/api/v1/projects", tok, "", nil)
	if code != 200 {
		t.Fatalf("projects: %d %v", code, res)
	}
	list := res["projects"].([]any)
	if len(list) != 2 {
		t.Fatalf("got %v projects, want 2 (a/r folded + only/r): %v", len(list), list)
	}
	first := list[0].(map[string]any) // most recent activity: pr-3's manual link session
	if str(first["repo_url"]) != "x/only/r" || num(first["session_count"]) != 1 || str(first["last_activity"]) == "" {
		t.Errorf("first project wrong: %v", first)
	}
	second := list[1].(map[string]any)
	if str(second["repo_url"]) != "x/a/r" || num(second["session_count"]) != 2 {
		t.Errorf("a/r project wrong (spellings must fold, dedup count): %v", second)
	}
	_ = r1 // session ids unused beyond ingest
}

// sort=started_at&order=asc works end to end; invalid values fall back to
// the default without erroring.
func TestSessionsSortOrderEndpoint(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	mk := func(ext, started string) {
		e.ingest(tok, map[string]any{"agent": "manual", "external_session_id": ext, "started_at": started,
			"messages": []map[string]any{{"seq": 1, "role": "user", "content": "x"}}})
	}
	mk("s-old", "2026-01-01T00:00:00Z")
	mk("s-new", "2026-03-01T00:00:00Z")

	_, res := e.do("GET", "/api/v1/sessions?sort=started_at&order=asc", tok, "", nil)
	sessions := res["sessions"].([]any)
	if num(sessions[0].(map[string]any)["id"]) > num(sessions[1].(map[string]any)["id"]) {
		t.Errorf("started_at asc must list the older session first: %v", sessions)
	}
	if str(sessions[0].(map[string]any)["external_session_id"]) != "s-old" {
		t.Errorf("first row = %v, want s-old", sessions[0])
	}

	if code, res := e.do("GET", "/api/v1/sessions?sort=bogus&order=sideways", tok, "", nil); code != 200 {
		t.Errorf("invalid sort/order must fall back, got %d %v", code, res)
	}
	// latest_commit surfaces the most recent link hash on list rows.
	e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", int64(num(res["sessions"].([]any)[0].(map[string]any)["id"]))), tok, "",
		map[string]any{"repo_url": "x/l/r", "commit_hash": "abcdef1234"})
	_, res2 := e.do("GET", "/api/v1/sessions?sort=started_at&order=asc", tok, "", nil)
	first := res2["sessions"].([]any)[0].(map[string]any)
	if str(first["latest_commit"]) != "abcdef1234" {
		t.Errorf("latest_commit = %v, want the newest link hash", first["latest_commit"])
	}
}

// /healthz is unauthenticated, returns ok, and carries the security headers.
func TestHealthz(t *testing.T) {
	e := newEnv(t)
	resp, body := get(t, e.ts.URL+"/healthz", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz: got %d, want 200", resp.StatusCode)
	}
	if body != "ok" {
		t.Errorf("healthz body = %q, want ok", body)
	}
}

// Every response (UI pages, API, healthz) carries the security headers.
func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	e.createUser("alice", "pw-secret-1", false)
	for _, path := range []string{"/login", "/app.js", "/healthz", "/install.sh"} {
		resp, _ := get(t, e.ts.URL+path, "")
		if resp.StatusCode == http.StatusInternalServerError {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
		for h, want := range map[string]string{
			"Content-Security-Policy": "default-src 'self'",
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
		} {
			if got := resp.Header.Get(h); got != want {
				t.Errorf("%s: %s = %q, want %q", path, h, got, want)
			}
		}
	}
	// API responses too.
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/api/auth/login", strings.NewReader(`{}`))
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Content-Security-Policy") != "default-src 'self'" {
		t.Error("API response missing CSP header")
	}
}

// Login is rate-limited per IP beyond the burst allowance.
func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	e.createUser("alice", "pw-secret-1", false)
	// 10 attempts per minute are allowed; wrong passwords do not lock the
	// account, only the IP for the window.
	for i := 0; i < 10; i++ {
		if code, _ := e.do("POST", "/api/auth/login", "", "", map[string]string{"username": "alice", "password": "wrong"}); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i+1, code)
		}
	}
	if code, _ := e.do("POST", "/api/auth/login", "", "", map[string]string{"username": "alice", "password": "pw-secret-1"}); code != http.StatusTooManyRequests {
		t.Errorf("11th attempt: got %d, want 429", code)
	}
	// The limiter is per IP: a different RemoteAddr still gets in. httptest
	// reuses 127.0.0.1, so verify the limiter directly instead.
	if !e.srv.login.allow("9.9.9.9") {
		t.Error("different IP must not be affected")
	}
}

// The ingest `project` field (marker-file association) backfills the
// session's repo_url when empty, and otherwise adds a commit-less
// membership link so the session joins the logical project too.
func TestIngestProjectField(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	// project only: repo_url backfilled (normalized), project listed.
	code, res := e.ingest(tok, map[string]any{
		"agent": "opencode", "external_session_id": "p1",
		"project":  "git@GitHub.com:Mono/Main.git",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "hi"}},
	})
	if code != 200 {
		t.Fatalf("ingest: %d %v", code, res)
	}
	sid := num(res["session_id"])
	code, detail := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid), tok, "", nil)
	if code != 200 || str(detail["session"].(map[string]any)["repo_url"]) != "github.com/Mono/Main" {
		t.Fatalf("repo backfill: %d %v", code, detail["session"])
	}

	// repo_url + different project: commit-less membership link added.
	code, res = e.ingest(tok, map[string]any{
		"agent": "opencode", "external_session_id": "p2",
		"repo_url": "x.com/a/r", "head_commit": "abc123",
		"project":  "x.com/mono/main",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "hi"}},
	})
	if code != 200 {
		t.Fatalf("ingest2: %d %v", code, res)
	}
	sid2 := num(res["session_id"])
	code, linksRes := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid2)+"/links", tok, "", nil)
	if code != 200 {
		t.Fatalf("links: %d", code)
	}
	var headLink, projectLink bool
	for _, raw := range linksRes["git_links"].([]any) {
		l := raw.(map[string]any)
		if str(l["repo_url"]) == "x.com/a/r" && str(l["commit_hash"]) == "abc123" {
			headLink = true
		}
		if str(l["repo_url"]) == "x.com/mono/main" && str(l["commit_hash"]) == "" && str(l["created_by"]) == "auto" {
			projectLink = true
		}
	}
	if !headLink || !projectLink {
		t.Errorf("links = %v, want head link + commit-less project link", linksRes["git_links"])
	}

	// The projects view folds everything: p1 under github.com/Mono/Main,
	// p2 under both its repo and the logical project.
	code, res = e.do("GET", "/api/v1/projects", tok, "", nil)
	if code != 200 {
		t.Fatalf("projects: %d", code)
	}
	got := map[string]float64{}
	for _, raw := range res["projects"].([]any) {
		p := raw.(map[string]any)
		got[str(p["repo_url"])] = num(p["session_count"])
	}
	if got["github.com/Mono/Main"] != 1 || got["x.com/a/r"] != 1 || got["x.com/mono/main"] != 1 {
		t.Errorf("projects = %v", got)
	}
}

// Ingest rejects message seq < 1.
func TestIngestSeqValidation(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)
	bad := map[string]any{"agent": "a", "external_session_id": "s",
		"messages": []map[string]any{{"seq": 0, "role": "user", "content": "x"}}}
	if code, res := e.ingest(tok, bad); code != http.StatusBadRequest {
		t.Errorf("seq=0: got %d %v, want 400", code, res)
	}
	badNeg := map[string]any{"agent": "a", "external_session_id": "s",
		"messages": []map[string]any{{"seq": -3, "role": "user", "content": "x"}}}
	if code, _ := e.ingest(tok, badNeg); code != http.StatusBadRequest {
		t.Errorf("seq=-3: got %d, want 400", code)
	}
	good := map[string]any{"agent": "a", "external_session_id": "s",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "x"}}}
	if code, _ := e.ingest(tok, good); code != http.StatusOK {
		t.Errorf("seq=1: got %d, want 200", code)
	}
}

// GET /sessions?q= returns per-session snippets with seq anchors and
// control-char markers; no q → no snippets field.
func TestSearchSnippetsEndpoint(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)
	e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "sn-e2e",
		"messages": []map[string]any{
			{"seq": 1, "role": "user", "content": "hello world opener"},
			{"seq": 2, "role": "assistant", "content": "the needle rests here"},
		},
	})

	code, res := e.do("GET", "/api/v1/sessions?q=needle", tok, "", nil)
	if code != 200 {
		t.Fatalf("search: %d %v", code, res)
	}
	sessions := res["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("got %v sessions, want 1", len(sessions))
	}
	row := sessions[0].(map[string]any)
	snippets, ok := row["snippets"].([]any)
	if !ok || len(snippets) != 1 {
		t.Fatalf("snippets missing or wrong: %v", row["snippets"])
	}
	sn := snippets[0].(map[string]any)
	if num(sn["seq"]) != 2 {
		t.Errorf("snippet seq = %v, want 2", sn["seq"])
	}
	if !strings.Contains(str(sn["text"]), "needle") || !strings.Contains(str(sn["text"]), "\x01") {
		t.Errorf("snippet text = %q, want marked hit", str(sn["text"]))
	}

	// Without q the snippets field is absent.
	_, res2 := e.do("GET", "/api/v1/sessions", tok, "", nil)
	for _, raw := range res2["sessions"].([]any) {
		if _, present := raw.(map[string]any)["snippets"]; present {
			t.Error("snippets must be omitted without q")
		}
	}
}

// The session detail endpoint pages its transcript via from_seq/limit
// (default: full transcript), and list rows carry message_count.
func TestSessionDetailPagingAndCounts(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	var msgs []map[string]any
	for i := 1; i <= 7; i++ {
		msgs = append(msgs, map[string]any{"seq": i, "role": "user", "content": fmt.Sprintf("m%d", i)})
	}
	_, res := e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "pg", "messages": msgs,
	})
	sid := int64(num(res["session_id"]))

	seqs := func(list []any) []int64 {
		var out []int64
		for _, m := range list {
			out = append(out, int64(num(m.(map[string]any)["seq"])))
		}
		return out
	}

	// Default: everything.
	_, d := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", sid), tok, "", nil)
	if got := seqs(d["messages"].([]any)); len(got) != 7 || got[0] != 1 || got[6] != 7 {
		t.Fatalf("full transcript: %v", got)
	}
	if num(d["session"].(map[string]any)["message_count"]) != 7 {
		t.Errorf("detail message_count = %v, want 7", d["session"].(map[string]any)["message_count"])
	}

	// Latest window.
	_, d = e.do("GET", fmt.Sprintf("/api/v1/sessions/%d?limit=3", sid), tok, "", nil)
	if got := seqs(d["messages"].([]any)); fmt.Sprint(got) != "[5 6 7]" {
		t.Fatalf("latest window: %v", got)
	}
	// Load earlier below seq 5.
	_, d = e.do("GET", fmt.Sprintf("/api/v1/sessions/%d?from_seq=5&limit=3", sid), tok, "", nil)
	if got := seqs(d["messages"].([]any)); fmt.Sprint(got) != "[2 3 4]" {
		t.Fatalf("earlier window: %v", got)
	}
	// Bad params.
	if code, _ := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d?from_seq=-1", sid), tok, "", nil); code != 400 {
		t.Errorf("negative from_seq: %d, want 400", code)
	}
	if code, _ := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d?limit=0", sid), tok, "", nil); code != 400 {
		t.Errorf("limit=0: %d, want 400", code)
	}
	if code, _ := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d?limit=9999", sid), tok, "", nil); code != 400 {
		t.Errorf("limit>5000: %d, want 400", code)
	}

	// List rows carry message_count too.
	_, l := e.do("GET", "/api/v1/sessions", tok, "", nil)
	rows := l["sessions"].([]any)
	if len(rows) != 1 || num(rows[0].(map[string]any)["message_count"]) != 7 {
		t.Fatalf("list message_count wrong: %v", rows)
	}
}

// GET /api/v1/sessions/{id}/links returns just the links, auth-guarded and
// ownership-isolated.
func TestSessionLinksEndpoint(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)

	_, res := e.ingest(tok1, map[string]any{
		"agent": "kimi-code", "external_session_id": "lk", "repo_url": "x/a/r", "head_commit": "aaa111",
	})
	sid := int64(num(res["session_id"]))

	if code, _ := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid)+"/links", "", "", nil); code != 401 {
		t.Errorf("anonymous links: %d, want 401", code)
	}
	if code, _ := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid)+"/links", tok2, "", nil); code != 404 {
		t.Errorf("other user's links: %d, want 404", code)
	}

	// Add a manual link, then the endpoint reflects both without messages.
	e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok1, "",
		map[string]any{"repo_url": "x/b/r", "commit_hash": "bbb222"})
	code, d := e.do("GET", "/api/v1/sessions/"+fmt.Sprint(sid)+"/links", tok1, "", nil)
	if code != 200 {
		t.Fatalf("links: %d %v", code, d)
	}
	links := d["git_links"].([]any)
	if len(links) != 2 {
		t.Fatalf("got %v links, want 2", len(links))
	}
	if _, hasMsgs := d["messages"]; hasMsgs {
		t.Error("links endpoint must not return messages")
	}
	for _, l := range links {
		lj := l.(map[string]any)
		if str(lj["repo_url"]) != "x/a/r" && str(lj["repo_url"]) != "x/b/r" {
			t.Errorf("unexpected link: %v", lj)
		}
	}
}

// Read-only tokens pass the query endpoints and are 403'd on every
// mutating one; the flag round-trips through the token APIs.
func TestReadOnlyTokenMatrix(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	rwTok := e.tokenFor(u)

	code, res := e.do("POST", "/api/v1/tokens", rwTok, "", map[string]any{"name": "ro", "read_only": true})
	if code != 201 || res["read_only"] != true {
		t.Fatalf("create read-only token: %d %v", code, res)
	}
	roTok, _ := res["token"].(string)

	// Seed one session with a link via the full token.
	_, r1 := e.ingest(rwTok, map[string]any{
		"agent": "kimi-code", "external_session_id": "ro-1", "repo_url": "x/a/r", "head_commit": "aaa111",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "hello"}},
	})
	sid := int64(num(r1["session_id"]))

	// Queries allowed.
	for _, path := range []string{
		"/api/v1/sessions", "/api/v1/projects",
		fmt.Sprintf("/api/v1/sessions/%d", sid), fmt.Sprintf("/api/v1/sessions/%d/links", sid),
		"/healthz",
	} {
		if code, _ := e.do("GET", path, roTok, "", nil); code != 200 {
			t.Errorf("GET %s with read-only token: %d, want 200", path, code)
		}
	}

	// Writes rejected.
	if code, _ := e.ingest(roTok, map[string]any{"agent": "a", "external_session_id": "x"}); code != 403 {
		t.Errorf("ingest with read-only token: %d, want 403", code)
	}
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), roTok, "",
		map[string]any{"repo_url": "x/b/r", "commit_hash": "bbb"}); code != 403 {
		t.Errorf("create link: %d, want 403", code)
	}
	if code, _ := e.do("DELETE", "/api/v1/links/1", roTok, "", nil); code != 403 {
		t.Errorf("delete link: %d, want 403", code)
	}
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/task", sid), roTok, "",
		map[string]any{"task": "x"}); code != 403 {
		t.Errorf("set task: %d, want 403", code)
	}
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/title", sid), roTok, "",
		map[string]any{"title": "x"}); code != 403 {
		t.Errorf("set title: %d, want 403", code)
	}
	if code, _ := e.do("POST", "/api/v1/tasks/rename", roTok, "",
		map[string]any{"from": "x", "to": "y"}); code != 403 {
		t.Errorf("rename task: %d, want 403", code)
	}
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/sessions/%d", sid), roTok, "", nil); code != 403 {
		t.Errorf("delete session: %d, want 403", code)
	}
	if code, _ := e.do("POST", "/api/v1/prune", roTok, "", map[string]string{"before": "2026-01-01T00:00:00Z"}); code != 403 {
		t.Errorf("prune: %d, want 403", code)
	}
	if code, _ := e.do("POST", "/api/v1/tokens", roTok, "", map[string]any{"name": "x"}); code != 403 {
		t.Errorf("create token: %d, want 403", code)
	}

	// The full token still writes, and the list API shows the flag.
	if code, _ := e.do("POST", "/api/v1/tokens", rwTok, "", map[string]any{"name": "ok"}); code != 201 {
		t.Errorf("full token blocked from write: %d", code)
	}
	_, tl := e.do("GET", "/api/v1/tokens", rwTok, "", nil)
	var sawRO bool
	for _, raw := range tl["tokens"].([]any) {
		tj := raw.(map[string]any)
		if tj["name"] == "ro" && tj["read_only"] == true {
			sawRO = true
		}
	}
	if !sawRO {
		t.Errorf("token list missing read_only flag: %v", tl["tokens"])
	}

	// Web session cookie (a human in the browser) is unaffected.
	cookie := e.loginCookie("alice", "pw-secret-1")
	if code, _ := e.do("GET", "/api/v1/sessions", "", cookie, nil); code != 200 {
		t.Errorf("session cookie read: %d", code)
	}
}

// DELETE /api/v1/sessions/{id} removes the session (owner-only); POST
// /api/v1/prune deletes old sessions and reports the count.
func TestDeleteAndPruneEndpoints(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)

	mk := func(tok, ext string, msgs int) int64 {
		var list []map[string]any
		for i := 0; i < msgs; i++ {
			list = append(list, map[string]any{"seq": i + 1, "role": "user", "content": "x"})
		}
		_, res := e.ingest(tok, map[string]any{"agent": "manual", "external_session_id": ext, "messages": list})
		return int64(num(res["session_id"]))
	}
	s1 := mk(tok1, "p1", 2)
	s2 := mk(tok1, "p2", 1)
	mk(tok2, "p3", 1) // other user, untouched

	// Ownership on delete.
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/sessions/%d", s1), tok2, "", nil); code != 404 {
		t.Errorf("cross-user delete: %d, want 404", code)
	}
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/sessions/%d", s1), tok1, "", nil); code != 204 {
		t.Errorf("delete: %d, want 204", code)
	}
	if code, _ := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", s1), tok1, "", nil); code != 404 {
		t.Errorf("deleted session still readable: %d", code)
	}

	// Prune validation.
	if code, _ := e.do("POST", "/api/v1/prune", tok1, "", map[string]string{"before": ""}); code != 400 {
		t.Errorf("missing before: %d, want 400", code)
	}
	if code, _ := e.do("POST", "/api/v1/prune", tok1, "", map[string]string{"before": "not-a-date"}); code != 400 {
		t.Errorf("bad before: %d, want 400", code)
	}
	// Prune with a far-future cutoff removes alice's remaining session.
	code, res := e.do("POST", "/api/v1/prune", tok1, "", map[string]string{"before": "2999-01-01T00:00:00Z"})
	if code != 200 || num(res["sessions_deleted"]) != 1 {
		t.Fatalf("prune: %d %v, want 1 deleted", code, res)
	}
	if code, _ := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", s2), tok1, "", nil); code != 404 {
		t.Errorf("pruned session still readable: %d", code)
	}
	// Bob's data intact.
	if code, l := e.do("GET", "/api/v1/sessions", tok2, "", nil); code != 200 || num(l["total"]) != 1 {
		t.Errorf("bob after alice's prune: %d total=%v", code, l["total"])
	}
}

// POST /api/v1/sessions/{id}/task sets/clears the task label (the web UI's
// way to link sessions into one group); owner-only, returns the session.
func TestSetTaskEndpoint(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)
	_, r := e.ingest(tok1, map[string]any{"agent": "manual", "external_session_id": "t1"})
	sid := int64(num(r["session_id"]))

	code, res := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/task", sid), tok1, "",
		map[string]any{"task": "payment"})
	if code != 200 {
		t.Fatalf("set task: %d %v", code, res)
	}
	if str(res["session"].(map[string]any)["task"]) != "payment" {
		t.Errorf("response task = %v", res["session"])
	}
	// The label is immediately usable as a list filter.
	if _, l := e.do("GET", "/api/v1/sessions?task=payment", tok1, "", nil); num(l["total"]) != 1 {
		t.Errorf("task filter after set: total=%v", l["total"])
	}
	// Other users cannot retitle it.
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/task", sid), tok2, "",
		map[string]any{"task": "x"}); code != 404 {
		t.Errorf("cross-user set task: %d, want 404", code)
	}
	// Clearing ungroups the session.
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/task", sid), tok1, "",
		map[string]any{"task": ""}); code != 200 {
		t.Errorf("clear task: %d", code)
	}
	if _, l := e.do("GET", "/api/v1/sessions?task=payment", tok1, "", nil); num(l["total"]) != 0 {
		t.Errorf("task filter after clear: total=%v", l["total"])
	}
}

// POST /api/v1/tasks/rename {from, to} relabels the caller's whole task
// group (empty to dissolves it); from is required, a missing from reports
// updated=0, read-only tokens are rejected.
func TestRenameTaskEndpoint(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)
	for _, ext := range []string{"g1", "g2"} {
		e.ingest(tok1, map[string]any{"agent": "manual", "external_session_id": ext, "task": "old"})
	}
	e.ingest(tok2, map[string]any{"agent": "manual", "external_session_id": "g3", "task": "old"})
	// A read-only token for the matrix-style check below.
	_, res := e.do("POST", "/api/v1/tokens", tok1, "", map[string]any{"name": "ro", "read_only": true})
	roTok, _ := res["token"].(string)

	code, res := e.do("POST", "/api/v1/tasks/rename", tok1, "",
		map[string]any{"from": "old", "to": "new"})
	if code != 200 || num(res["updated"]) != 2 {
		t.Fatalf("rename: %d %v, want 200 updated=2", code, res)
	}
	if _, l := e.do("GET", "/api/v1/sessions?task=new", tok1, "", nil); num(l["total"]) != 2 {
		t.Errorf("task filter after rename: total=%v, want 2", l["total"])
	}
	// Bob's group is isolated.
	if _, l := e.do("GET", "/api/v1/sessions?task=old", tok2, "", nil); num(l["total"]) != 1 {
		t.Errorf("bob's group touched by alice's rename: total=%v", l["total"])
	}
	// Dissolve with an empty to.
	if code, res := e.do("POST", "/api/v1/tasks/rename", tok1, "",
		map[string]any{"from": "new", "to": ""}); code != 200 || num(res["updated"]) != 2 {
		t.Errorf("dissolve: %d %v, want 200 updated=2", code, res)
	}
	if _, l := e.do("GET", "/api/v1/sessions?task=new", tok1, "", nil); num(l["total"]) != 0 {
		t.Errorf("task filter after dissolve: total=%v", l["total"])
	}
	// from is required.
	if code, _ := e.do("POST", "/api/v1/tasks/rename", tok1, "",
		map[string]any{"from": "", "to": "x"}); code != 400 {
		t.Errorf("empty from: %d, want 400", code)
	}
	// Missing from is not an error.
	if code, res := e.do("POST", "/api/v1/tasks/rename", tok1, "",
		map[string]any{"from": "nope", "to": "x"}); code != 200 || num(res["updated"]) != 0 {
		t.Errorf("missing from: %d %v, want 200 updated=0", code, res)
	}
	// Read-only tokens cannot rename.
	if code, _ := e.do("POST", "/api/v1/tasks/rename", roTok, "",
		map[string]any{"from": "old", "to": "x"}); code != 403 {
		t.Errorf("read-only rename: %d, want 403", code)
	}
}

// POST /api/v1/sessions/{id}/title {title} renames the session (empty
// allowed); owner-only (404 otherwise), read-only tokens rejected.
func TestSetTitleEndpoint(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)
	_, r := e.ingest(tok1, map[string]any{
		"agent": "manual", "external_session_id": "t1", "title": "original"})
	sid := int64(num(r["session_id"]))

	code, res := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/title", sid), tok1, "",
		map[string]any{"title": "renamed"})
	if code != 200 {
		t.Fatalf("set title: %d %v", code, res)
	}
	if str(res["session"].(map[string]any)["title"]) != "renamed" {
		t.Errorf("response title = %v", res["session"])
	}
	if num(res["session"].(map[string]any)["id"]) != float64(sid) {
		t.Errorf("response session id = %v", res["session"])
	}
	// Empty title is allowed.
	if code, res := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/title", sid), tok1, "",
		map[string]any{"title": ""}); code != 200 || str(res["session"].(map[string]any)["title"]) != "" {
		t.Errorf("clear title: %d %v", code, res)
	}
	// Other users cannot rename.
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/title", sid), tok2, "",
		map[string]any{"title": "x"}); code != 404 {
		t.Errorf("cross-user set title: %d, want 404", code)
	}
	// Read-only tokens cannot rename.
	_, tr := e.do("POST", "/api/v1/tokens", tok1, "", map[string]any{"name": "ro", "read_only": true})
	roTok, _ := tr["token"].(string)
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/title", sid), roTok, "",
		map[string]any{"title": "x"}); code != 403 {
		t.Errorf("read-only set title: %d, want 403", code)
	}
	// Bad session id.
	if code, _ := e.do("POST", "/api/v1/sessions/abc/title", tok1, "",
		map[string]any{"title": "x"}); code != 400 {
		t.Errorf("bad session id: %d, want 400", code)
	}
}

// GET /api/v1/tasks/{label}/transcript returns the group's sessions and the
// merged message timeline (user-isolated); the label round-trips through
// PathUnescape (spaces/slashes); anonymous is 401, read-only tokens may
// read it.
func TestTaskTranscriptEndpoint(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)

	_, r1 := e.ingest(tok1, map[string]any{
		"agent": "kimi-code", "external_session_id": "r1", "task": "relay", "title": "first leg",
		"messages": []map[string]any{
			{"seq": 1, "role": "user", "content": "first message", "created_at": "2026-01-01T10:00:00Z"}},
	})
	_, r2 := e.ingest(tok1, map[string]any{
		"agent": "opencode", "external_session_id": "r2", "task": "relay", "title": "second leg",
		"messages": []map[string]any{
			{"seq": 1, "role": "assistant", "content": "second message", "created_at": "2026-01-01T11:00:00Z"}},
	})
	sid1, sid2 := num(r1["session_id"]), num(r2["session_id"])
	e.ingest(tok2, map[string]any{
		"agent": "zcode", "external_session_id": "r3", "task": "relay",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "bob message"}},
	})

	code, res := e.do("GET", "/api/v1/tasks/relay/transcript", tok1, "", nil)
	if code != 200 {
		t.Fatalf("transcript: %d %v", code, res)
	}
	sessions := res["sessions"].([]any)
	if len(sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 (user-isolated)", len(sessions))
	}
	first := sessions[0].(map[string]any)
	if num(first["id"]) != sid1 || num(first["message_count"]) != 1 {
		t.Errorf("first session wrong: %v", first)
	}
	entries := res["entries"].([]any)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	e1 := entries[0].(map[string]any)
	if num(e1["session_id"]) != sid1 || str(e1["agent"]) != "kimi-code" ||
		str(e1["session_title"]) != "first leg" || num(e1["seq"]) != 1 ||
		str(e1["role"]) != "user" || str(e1["content"]) != "first message" ||
		str(e1["created_at"]) != "2026-01-01T10:00:00Z" {
		t.Errorf("entry[0] fields wrong: %v", e1)
	}
	if num(entries[1].(map[string]any)["session_id"]) != sid2 {
		t.Errorf("entries not interleaved oldest-first: %v", entries)
	}

	// limit keeps the newest entry.
	_, limited := e.do("GET", "/api/v1/tasks/relay/transcript?limit=1", tok1, "", nil)
	le := limited["entries"].([]any)
	if len(le) != 1 || str(le[0].(map[string]any)["content"]) != "second message" {
		t.Errorf("limit=1: %v, want the newest entry", le)
	}
	if code, _ := e.do("GET", "/api/v1/tasks/relay/transcript?limit=0", tok1, "", nil); code != 400 {
		t.Errorf("limit=0: %d, want 400", code)
	}

	// Bob sees only his own group member.
	_, bRes := e.do("GET", "/api/v1/tasks/relay/transcript", tok2, "", nil)
	if n := len(bRes["sessions"].([]any)); n != 1 {
		t.Errorf("bob's sessions = %d, want 1", n)
	}

	// Label with a space and a slash round-trips through PathUnescape.
	e.ingest(tok1, map[string]any{
		"agent": "manual", "external_session_id": "r4", "task": "sp ace/sl",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "sp message"}},
	})
	if code, res := e.do("GET", "/api/v1/tasks/sp%20ace%2Fsl/transcript", tok1, "", nil); code != 200 ||
		len(res["sessions"].([]any)) != 1 || len(res["entries"].([]any)) != 1 {
		t.Errorf("special-char label: %d %v, want 200 with 1 session/entry", code, res)
	}

	// Anonymous is rejected; read-only tokens may read (GET endpoint).
	if code, _ := e.do("GET", "/api/v1/tasks/relay/transcript", "", "", nil); code != 401 {
		t.Errorf("anonymous transcript: %d, want 401", code)
	}
	_, tr := e.do("POST", "/api/v1/tokens", tok1, "", map[string]any{"name": "ro", "read_only": true})
	roTok, _ := tr["token"].(string)
	if code, _ := e.do("GET", "/api/v1/tasks/relay/transcript", roTok, "", nil); code != 200 {
		t.Errorf("read-only transcript: %d, want 200", code)
	}

	// Unknown label: 200 with empty lists (matches list-endpoint semantics).
	if code, res := e.do("GET", "/api/v1/tasks/missing/transcript", tok1, "", nil); code != 200 ||
		len(res["sessions"].([]any)) != 0 || len(res["entries"].([]any)) != 0 {
		t.Errorf("unknown label: %d %v, want 200 empty", code, res)
	}
}

func TestIngestValidation(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	if code, _ := e.ingest(tok, map[string]any{"external_session_id": "s"}); code != 400 {
		t.Errorf("missing agent: got %d, want 400", code)
	}
	if code, _ := e.ingest(tok, map[string]any{"agent": "a"}); code != 400 {
		t.Errorf("missing external_session_id: got %d, want 400", code)
	}
	bad := map[string]any{"agent": "a", "external_session_id": "s",
		"messages": []map[string]any{{"seq": 1, "role": "robot", "content": "x"}}}
	if code, _ := e.ingest(tok, bad); code != 400 {
		t.Errorf("bad role: got %d, want 400", code)
	}
	if code, _ := e.do("POST", "/api/v1/ingest", tok, "", "not-json"); code != 400 {
		t.Errorf("bad json: got %d, want 400", code)
	}
}

func TestUserIsolation(t *testing.T) {
	e := newEnv(t)
	u1 := e.createUser("alice", "pw-secret-1", false)
	u2 := e.createUser("bob", "pw-secret-2", false)
	tok1, tok2 := e.tokenFor(u1), e.tokenFor(u2)

	_, r1 := e.ingest(tok1, map[string]any{
		"agent": "kimi-code", "external_session_id": "mine", "repo_url": "git@x:a/r.git",
		"messages": []map[string]any{{"seq": 1, "role": "user", "content": "alice secret topic"}}})
	_, r2 := e.ingest(tok2, map[string]any{
		"agent": "opencode", "external_session_id": "theirs", "repo_url": "git@x:b/r.git",
		"head_commit": "bbb111",
		"messages":    []map[string]any{{"seq": 1, "role": "user", "content": "bob other topic"}}})
	sid1, sid2 := int64(num(r1["session_id"])), int64(num(r2["session_id"]))

	code, list := e.do("GET", "/api/v1/sessions", tok1, "", nil)
	if code != 200 {
		t.Fatalf("list: %d", code)
	}
	if num(list["total"]) != 1 {
		t.Errorf("alice sees %v sessions, want 1", list["total"])
	}
	sessions := list["sessions"].([]any)
	if got := str(sessions[0].(map[string]any)["external_session_id"]); got != "mine" {
		t.Errorf("alice sees session %q, want own", got)
	}

	if code, _ := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", sid2), tok1, "", nil); code != 404 {
		t.Errorf("alice reading bob's session: got %d, want 404", code)
	}
	linkBody := map[string]any{"repo_url": "git@x:c/r.git", "commit_hash": "fff000"}
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid2), tok1, "", linkBody); code != 404 {
		t.Errorf("alice linking bob's session: got %d, want 404", code)
	}
	// Bob's auto link (from head_commit) exists as link id 1.
	if code, _ := e.do("DELETE", "/api/v1/links/1", tok1, "", nil); code != 404 {
		t.Errorf("alice deleting bob's link: got %d, want 404", code)
	}
	// Alice's own link on her own session works.
	if code, res := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid1), tok1, "", linkBody); code != 201 {
		t.Errorf("manual link: got %d, want 201 (%v)", code, res)
	}
	// FTS must not leak across users.
	if code, list := e.do("GET", "/api/v1/sessions?q=bob+other+topic", tok1, "", nil); code != 200 || num(list["total"]) != 0 {
		t.Errorf("FTS leaked across users: %v", list)
	}
}

func TestLoginAndUserAdmin(t *testing.T) {
	e := newEnv(t)
	e.createUser("root", "root-pw-123", true)
	e.createUser("peon", "peon-pw-123", false)

	// Wrong password and unknown user.
	if code, _ := e.do("POST", "/api/auth/login", "", "", map[string]string{"username": "root", "password": "wrong"}); code != 401 {
		t.Errorf("wrong password: got %d, want 401", code)
	}
	if code, _ := e.do("POST", "/api/auth/login", "", "", map[string]string{"username": "ghost", "password": "x"}); code != 401 {
		t.Errorf("unknown user: got %d, want 401", code)
	}

	adminCookie := e.loginCookie("root", "root-pw-123")
	peonCookie := e.loginCookie("peon", "peon-pw-123")

	// Admin creates a user via session cookie.
	code, res := e.do("POST", "/api/v1/users", "", adminCookie, map[string]any{"username": "newbie", "password": "n-pw-12345"})
	if code != 201 {
		t.Fatalf("admin create user: %d %v", code, res)
	}
	if !strings.Contains(fmt.Sprint(res), "newbie") {
		t.Errorf("unexpected create response: %v", res)
	}
	// Duplicate username.
	if code, _ := e.do("POST", "/api/v1/users", "", adminCookie, map[string]any{"username": "newbie", "password": "n-pw-12345"}); code != 409 {
		t.Errorf("duplicate user: got %d, want 409", code)
	}
	// Non-admin via cookie.
	if code, _ := e.do("POST", "/api/v1/users", "", peonCookie, map[string]any{"username": "x", "password": "y"}); code != 403 {
		t.Errorf("non-admin cookie: got %d, want 403", code)
	}
	// Non-admin via bearer token.
	peonTok := e.tokenFor(e.getUser("peon"))
	if code, _ := e.do("POST", "/api/v1/users", peonTok, "", map[string]any{"username": "x", "password": "y"}); code != 403 {
		t.Errorf("non-admin bearer: got %d, want 403", code)
	}
	// Missing auth.
	if code, _ := e.do("POST", "/api/v1/users", "", "", map[string]any{"username": "x", "password": "y"}); code != 401 {
		t.Errorf("no auth: got %d, want 401", code)
	}
}

func TestTokenLifecycle(t *testing.T) {
	e := newEnv(t)
	e.createUser("alice", "pw-secret-1", false)
	cookie := e.loginCookie("alice", "pw-secret-1")

	code, res := e.do("POST", "/api/v1/tokens", "", cookie, map[string]string{"name": "ci"})
	if code != 201 {
		t.Fatalf("create token: %d %v", code, res)
	}
	newToken := str(res["token"])
	tokenID := int64(num(res["id"]))
	if !strings.HasPrefix(newToken, "rk_") {
		t.Errorf("token prefix: %q", newToken)
	}

	// New token authenticates.
	if code, _ := e.do("GET", "/api/v1/sessions", newToken, "", nil); code != 200 {
		t.Errorf("new token rejected: %d", code)
	}

	code, res = e.do("GET", "/api/v1/tokens", "", cookie, nil)
	if code != 200 {
		t.Fatalf("list tokens: %d", code)
	}
	tokens := res["tokens"].([]any)
	if len(tokens) != 1 {
		t.Fatalf("got %d tokens, want 1", len(tokens))
	}
	tj := tokens[0].(map[string]any)
	if str(tj["name"]) != "ci" || num(tj["id"]) != float64(tokenID) {
		t.Errorf("token entry wrong: %v", tj)
	}
	if strings.Contains(fmt.Sprint(tj), "rk_") {
		t.Errorf("token list leaked plaintext token")
	}

	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", tokenID), "", cookie, nil); code != 204 {
		t.Errorf("delete token: got %d, want 204", code)
	}
	if code, _ := e.do("GET", "/api/v1/sessions", newToken, "", nil); code != 401 {
		t.Errorf("revoked token still works: %d", code)
	}
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", tokenID), "", cookie, nil); code != 404 {
		t.Errorf("double delete: got %d, want 404", code)
	}

	// Token of another user cannot be deleted.
	u2 := e.createUser("bob", "pw-secret-2", false)
	bobTokRec, err := e.st.CreateAPIToken(u2.ID, "b", "hash-bob")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", bobTokRec.ID), "", cookie, nil); code != 404 {
		t.Errorf("cross-user token delete: got %d, want 404", code)
	}
}

func TestListSessionsEndpointFilters(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)

	_, r1 := e.ingest(tok, map[string]any{
		"agent": "kimi-code", "external_session_id": "s1", "repo_url": "git@x:a/r.git",
		"head_commit": "abc123def",
		"messages":    []map[string]any{{"seq": 1, "role": "user", "content": "database pool tuning"}}})
	_, r2 := e.ingest(tok, map[string]any{
		"agent": "opencode", "external_session_id": "s2", "repo_url": "git@x:b/r.git",
		"started_at": "2026-01-01T00:00:00Z",
		"messages":   []map[string]any{{"seq": 1, "role": "user", "content": "something else entirely"}}})
	if num(r1["session_id"]) == 0 || num(r2["session_id"]) == 0 {
		t.Fatal("ingest failed")
	}

	cases := []struct {
		query string
		want  int
	}{
		{"", 2},
		{"?repo=git@x:a/r.git", 1},
		{"?repo=git@x:nope.git", 0},
		{"?agent=opencode", 1},
		{"?commit=abc12", 1},
		{"?q=pool+tuning", 1},
		{"?q=nothing+matches+this", 0},
		{"?from=2025-01-01T00:00:00Z&to=2026-06-01T00:00:00Z", 1}, // s2 started_at set
		{"?limit=1", 2}, // limit pages results but total stays 2
	}
	for _, tc := range cases {
		code, res := e.do("GET", "/api/v1/sessions"+tc.query, tok, "", nil)
		if code != 200 {
			t.Errorf("%q: status %d", tc.query, code)
			continue
		}
		if got := int(num(res["total"])); got != tc.want {
			t.Errorf("%q: total %d, want %d", tc.query, got, tc.want)
		}
	}
	if code, _ := e.do("GET", "/api/v1/sessions?from=yesterday", tok, "", nil); code != 400 {
		t.Errorf("bad from: got %d, want 400", code)
	}

	// Pagination consistency: limit=1&offset=1 returns the second session.
	_, page := e.do("GET", "/api/v1/sessions?limit=1&offset=1", tok, "", nil)
	sessions := page["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("page size %d, want 1", len(sessions))
	}
	if str(sessions[0].(map[string]any)["agent"]) != "kimi-code" {
		t.Errorf("offset page returned wrong session: %v", sessions[0])
	}
}

func TestManualLinkLifecycle(t *testing.T) {
	e := newEnv(t)
	u := e.createUser("alice", "pw-secret-1", false)
	tok := e.tokenFor(u)
	_, r := e.ingest(tok, map[string]any{"agent": "manual", "external_session_id": "s1"})
	sid := int64(num(r["session_id"]))

	code, l1 := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok, "",
		map[string]any{"repo_url": "git@x:c/r.git", "commit_hash": "fff000", "note": "hotfix"})
	if code != 201 {
		t.Fatalf("create link: %d %v", code, l1)
	}
	linkID := int64(num(l1["id"]))
	if str(l1["created_by"]) != "manual" {
		t.Errorf("created_by = %v", l1["created_by"])
	}
	// Duplicate returns existing with 200.
	code, l2 := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok, "",
		map[string]any{"repo_url": "git@x:c/r.git", "commit_hash": "fff000"})
	if code != 200 || num(l2["id"]) != float64(linkID) || str(l2["note"]) != "hotfix" {
		t.Errorf("duplicate link: %d %v", code, l2)
	}
	// commit_hash is optional since project-only links: omitting it creates
	// a "belongs to repo" link (empty hash), which is deletable as usual.
	code, pl := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok, "", map[string]any{"repo_url": "x/proj-only"})
	if code != 201 || str(pl["commit_hash"]) != "" {
		t.Fatalf("project-only link: %d %v", code, pl)
	}
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/links/%d", int64(num(pl["id"]))), tok, "", nil); code != 204 {
		t.Errorf("delete project-only link: got %d, want 204", code)
	}
	// repo_url is still required.
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok, "", map[string]any{"commit_hash": "x"}); code != 400 {
		t.Errorf("missing repo: got %d, want 400", code)
	}
	// Bad session id.
	if code, _ := e.do("POST", "/api/v1/sessions/abc/links", tok, "", map[string]any{"repo_url": "x", "commit_hash": "y"}); code != 400 {
		t.Errorf("bad session id: got %d, want 400", code)
	}
	// Delete.
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/links/%d", linkID), tok, "", nil); code != 204 {
		t.Errorf("delete link: got %d, want 204", code)
	}
	if code, _ := e.do("DELETE", fmt.Sprintf("/api/v1/links/%d", linkID), tok, "", nil); code != 404 {
		t.Errorf("double delete: got %d, want 404", code)
	}
	_, detail := e.do("GET", fmt.Sprintf("/api/v1/sessions/%d", sid), tok, "", nil)
	if n := len(detail["git_links"].([]any)); n != 0 {
		t.Errorf("links after delete: %d", n)
	}
}
