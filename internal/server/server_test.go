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
	ts := httptest.NewServer(New(st, au).Handler())
	t.Cleanup(ts.Close)
	return &testEnv{ts: ts, st: st, au: au, t: t}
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
	if str(detail["session"].(map[string]any)["repo_url"]) != "git@x:a/r.git" {
		t.Errorf("session repo_url not stored")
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
	// Missing fields.
	if code, _ := e.do("POST", fmt.Sprintf("/api/v1/sessions/%d/links", sid), tok, "", map[string]any{"repo_url": "x"}); code != 400 {
		t.Errorf("missing commit: got %d, want 400", code)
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
