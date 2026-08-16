package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func get(t *testing.T, url, cookie string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func TestUIAnonymousAccess(t *testing.T) {
	e := newEnv(t)

	// Pages redirect anonymous visitors to /login.
	for _, p := range []string{"/", "/session", "/tokens", "/users"} {
		resp, _ := get(t, e.ts.URL+p, "")
		if resp.StatusCode != http.StatusFound {
			t.Errorf("%s anonymous: got %d, want 302", p, resp.StatusCode)
			continue
		}
		if loc := resp.Header.Get("Location"); loc != "/login" {
			t.Errorf("%s anonymous: Location = %q, want /login", p, loc)
		}
	}

	// Login page serves HTML without a session.
	resp, body := get(t, e.ts.URL+"/login", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/login: got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("/login content-type = %q", ct)
	}
	if !strings.Contains(body, "login-form") {
		t.Error("/login body missing login form marker")
	}

	// Static assets are public.
	for path, wantCT := range map[string]string{
		"/app.js":    "text/javascript",
		"/style.css": "text/css",
	} {
		resp, body := get(t, e.ts.URL+path, "")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: got %d", path, resp.StatusCode)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, wantCT) {
			t.Errorf("%s content-type = %q, want %s", path, ct, wantCT)
		}
		if len(body) == 0 {
			t.Errorf("%s is empty", path)
		}
	}

	// API stays guarded for anonymous requests.
	resp, _ = get(t, e.ts.URL+"/api/v1/sessions", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous API: got %d, want 401", resp.StatusCode)
	}
}

func TestUIPagesWithSession(t *testing.T) {
	e := newEnv(t)
	e.createUser("alice", "pw-secret-1", false)
	e.createUser("root", "root-pw-123", true)
	alice := e.loginCookie("alice", "pw-secret-1")
	root := e.loginCookie("root", "root-pw-123")

	for _, p := range []string{"/", "/session", "/tokens"} {
		resp, body := get(t, e.ts.URL+p, alice)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s with session: got %d", p, resp.StatusCode)
			continue
		}
		if !strings.Contains(body, "topbar") && !strings.Contains(body, "id=\"results\"") &&
			!strings.Contains(body, "id=\"transcript\"") && !strings.Contains(body, "token-form") {
			t.Errorf("%s body missing expected mount point", p)
		}
	}

	// Non-admin is bounced off the users page.
	resp, _ := get(t, e.ts.URL+"/users", alice)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Errorf("/users as non-admin: %d Location=%q, want 302 /", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Admin gets it.
	resp, body := get(t, e.ts.URL+"/users", root)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "user-form") {
		t.Errorf("/users as admin: %d", resp.StatusCode)
	}
	// Signed-in user on /login is bounced to /.
	resp, _ = get(t, e.ts.URL+"/login", alice)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Errorf("/login signed in: %d Location=%q, want 302 /", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestLogoutAndMe(t *testing.T) {
	e := newEnv(t)
	e.createUser("alice", "pw-secret-1", false)
	cookie := e.loginCookie("alice", "pw-secret-1")

	code, me := e.do("GET", "/api/auth/me", "", cookie, nil)
	if code != http.StatusOK {
		t.Fatalf("me: got %d", code)
	}
	if me["username"] != "alice" || me["is_admin"] != false {
		t.Errorf("me = %v", me)
	}
	if _, ok := me["password_bcrypt"]; ok {
		t.Error("me leaked password hash")
	}

	// Anonymous me is rejected.
	if code, _ := e.do("GET", "/api/auth/me", "", "", nil); code != http.StatusUnauthorized {
		t.Errorf("anonymous me: got %d, want 401", code)
	}

	// Logout clears the cookie.
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/api/auth/logout", nil)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("logout: got %d, want 204", resp.StatusCode)
	}
	found := false
	for _, c := range resp.Cookies() {
		if c.Name == "recall_session" && c.MaxAge < 0 {
			found = true
		}
	}
	if !found {
		t.Error("logout did not expire the session cookie")
	}
}

func TestListUsersAdminOnly(t *testing.T) {
	e := newEnv(t)
	e.createUser("root", "root-pw-123", true)
	e.createUser("peon", "peon-pw-123", false)
	rootCookie := e.loginCookie("root", "root-pw-123")
	peonCookie := e.loginCookie("peon", "peon-pw-123")

	code, res := e.do("GET", "/api/v1/users", "", rootCookie, nil)
	if code != http.StatusOK {
		t.Fatalf("admin list users: got %d %v", code, res)
	}
	users := res["users"].([]any)
	if len(users) != 2 {
		t.Fatalf("got %d users, want 2", len(users))
	}
	first := users[0].(map[string]any)
	if first["username"] != "root" || first["is_admin"] != true {
		t.Errorf("first user = %v", first)
	}
	if strings.Contains(fmt.Sprintf("%v", res), "password_bcrypt") {
		t.Error("user list leaked password hash")
	}

	if code, _ := e.do("GET", "/api/v1/users", "", peonCookie, nil); code != http.StatusForbidden {
		t.Errorf("non-admin list users: got %d, want 403", code)
	}
	if code, _ := e.do("GET", "/api/v1/users", "", "", nil); code != http.StatusUnauthorized {
		t.Errorf("anonymous list users: got %d, want 401", code)
	}
	// Bearer token of an admin also works.
	adminTok := e.tokenFor(e.getUser("root"))
	if code, _ := e.do("GET", "/api/v1/users", adminTok, "", nil); code != http.StatusOK {
		t.Errorf("admin bearer list users: got %d, want 200", code)
	}
}
