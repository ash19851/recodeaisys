package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"recordaisys/internal/store"
)

func newService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/auth-test.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	au, err := NewService(st)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return au, st
}

func mustUser(t *testing.T, st *store.Store, name string) *store.User {
	t.Helper()
	hash, err := HashPassword("pw-" + name)
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(name, hash, false)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newTokenFor(t *testing.T, st *store.Store, u *store.User, readOnly bool) string {
	t.Helper()
	tok, hash, err := GenerateAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAPITokenFlag(u.ID, "t", hash, readOnly); err != nil {
		t.Fatal(err)
	}
	return tok
}

// ---- bcrypt password path ----

func TestPasswordHashing(t *testing.T) {
	hash, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(hash, "s3cret") {
		t.Error("correct password rejected")
	}
	if CheckPassword(hash, "wrong") || CheckPassword(hash, "") {
		t.Error("wrong password accepted")
	}
	if hash == "s3cret" || strings.Contains(hash, "s3cret") {
		t.Error("hash leaks plaintext")
	}
}

// ---- session cookie signing / verification ----

func TestSessionSignVerifyRoundTrip(t *testing.T) {
	au, _ := newService(t)
	token := au.signSession(42, time.Now().Add(sessionTTL))
	userID, ok := au.verifySessionToken(token)
	if !ok || userID != 42 {
		t.Fatalf("round trip: ok=%v userID=%d, want 42", ok, userID)
	}
}

func TestSessionExpired(t *testing.T) {
	au, _ := newService(t)
	token := au.signSession(7, time.Now().Add(-time.Second))
	if _, ok := au.verifySessionToken(token); ok {
		t.Error("expired session accepted")
	}
}

func TestSessionTamperRejected(t *testing.T) {
	au, _ := newService(t)
	valid := au.signSession(7, time.Now().Add(sessionTTL))

	// Bump the userID inside the payload, keep the (now wrong) MAC.
	parts := strings.Split(valid, ".")
	bumped := "8." + parts[1] + "." + parts[2]
	if _, ok := au.verifySessionToken(bumped); ok {
		t.Error("tampered userID accepted")
	}
	// Flip a character of the MAC itself.
	tamperedMAC := parts[0] + "." + parts[1] + "." + flipLast(parts[2])
	if _, ok := au.verifySessionToken(tamperedMAC); ok {
		t.Error("tampered MAC accepted")
	}
	// Structural garbage.
	for _, bad := range []string{"", "1.2", "1.2.3.4", "not.a.token", "x.y.z"} {
		if _, ok := au.verifySessionToken(bad); ok {
			t.Errorf("malformed token %q accepted", bad)
		}
	}
	// A token signed by a DIFFERENT secret (fresh service → new secret)
	// must not verify against this one.
	other, _ := newService(t)
	foreign := other.signSession(7, time.Now().Add(sessionTTL))
	if _, ok := au.verifySessionToken(foreign); ok {
		t.Error("foreign-secret token accepted")
	}
}

func flipLast(s string) string {
	b := []byte(s)
	if len(b) == 0 {
		return s
	}
	if b[len(b)-1] == 'A' {
		b[len(b)-1] = 'B'
	} else {
		b[len(b)-1] = 'A'
	}
	return string(b)
}

func TestIssueAndClearSessionCookie(t *testing.T) {
	au, st := newService(t)
	u := mustUser(t, st, "alice")

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	au.IssueSessionCookie(w, r, u.ID)
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("session cookie not issued")
	}
	if cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie attrs wrong: %+v", cookie)
	}

	// The issued cookie resolves back to the user…
	r2 := httptest.NewRequest(http.MethodGet, "/", nil)
	r2.AddCookie(cookie)
	if got := au.SessionUser(r2); got == nil || got.ID != u.ID {
		t.Errorf("SessionUser from issued cookie: %+v, want id %d", got, u.ID)
	}

	// …and clearing expires it.
	w2 := httptest.NewRecorder()
	au.ClearSessionCookie(w2)
	var cleared *http.Cookie
	for _, c := range w2.Result().Cookies() {
		if c.Name == CookieName {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("clear cookie wrong: %+v", cleared)
	}
	r3 := httptest.NewRequest(http.MethodGet, "/", nil)
	r3.AddCookie(cleared)
	if got := au.SessionUser(r3); got != nil {
		t.Errorf("expired cookie still resolves: %+v", got)
	}
}

// ---- bearer token authentication ----

func TestAuthenticateToken(t *testing.T) {
	au, st := newService(t)
	u := mustUser(t, st, "alice")
	tok := newTokenFor(t, st, u, false)

	got, err := au.AuthenticateToken(tok)
	if err != nil || got == nil || got.ID != u.ID {
		t.Fatalf("valid token: %+v err=%v", got, err)
	}
	// Auth also refreshes last_used_at (throttled).
	after, _ := st.GetAPITokenByHash(HashToken(tok))
	if after.LastUsedAt == nil {
		t.Error("last_used_at not touched")
	}

	if got, err := au.AuthenticateToken("rk_totally-wrong"); err != ErrUnauthorized || got != nil {
		t.Errorf("unknown token: %+v err=%v, want ErrUnauthorized", got, err)
	}
	if got, err := au.AuthenticateToken(""); err != ErrUnauthorized || got != nil {
		t.Errorf("empty token: %+v err=%v, want ErrUnauthorized", got, err)
	}
}

// ---- middleware: read-only flag propagation ----

// read-only detection must flow through RequireAuth into RequireWrite.
func TestRequireAuthReadOnlyPropagation(t *testing.T) {
	au, st := newService(t)
	u := mustUser(t, st, "alice")
	roTok := newTokenFor(t, st, u, true)
	rwTok := newTokenFor(t, st, u, false)
	cookie := ""
	{
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		au.IssueSessionCookie(w, r, u.ID)
		for _, c := range w.Result().Cookies() {
			if c.Name == CookieName {
				cookie = CookieName + "=" + c.Value
			}
		}
	}

	// probe asserts that the read-only context flag equals wantReadOnly and
	// the user is alice; anything else fails with a distinctive status.
	probe := func(wantReadOnly bool) http.Handler {
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if v, _ := r.Context().Value(readOnlyKey).(bool); v != wantReadOnly {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			if got := UserFrom(r); got == nil || got.ID != u.ID {
				w.WriteHeader(http.StatusExpectationFailed)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
		return au.RequireAuth(inner)
	}

	do := func(h http.Handler, auth string) int {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		if strings.HasPrefix(auth, "rk_") {
			req.Header.Set("Authorization", "Bearer "+auth)
		} else if auth != "" {
			req.Header.Set("Cookie", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}

	// Read-only flag: true for the RO token, false for RW token and cookie.
	if got := do(probe(true), roTok); got != http.StatusOK {
		t.Errorf("RO token should carry the flag: %d", got)
	}
	if got := do(probe(false), rwTok); got != http.StatusOK {
		t.Errorf("RW token must not carry the flag: %d", got)
	}
	if got := do(probe(false), cookie); got != http.StatusOK {
		t.Errorf("session cookie must not carry the flag: %d", got)
	}

	// RequireWrite: RO token → 403; RW token and cookie → pass.
	write := au.RequireAuth(au.RequireWrite(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	if got := do(write, roTok); got != http.StatusForbidden {
		t.Errorf("RO token on write endpoint: %d, want 403", got)
	}
	if got := do(write, rwTok); got != http.StatusOK {
		t.Errorf("RW token on write endpoint: %d", got)
	}
	if got := do(write, cookie); got != http.StatusOK {
		t.Errorf("cookie on write endpoint: %d", got)
	}
	if got := do(write, ""); got != http.StatusUnauthorized {
		t.Errorf("anonymous: %d, want 401", got)
	}
}

// RequireAdmin rejects anonymous, non-admin and missing-user contexts.
func TestRequireAdmin(t *testing.T) {
	au, st := newService(t)
	adminHash, _ := HashPassword("x")
	admin, err := st.CreateUser("root", adminHash, true)
	if err != nil {
		t.Fatal(err)
	}
	st.CreateUser("peon", "x", false) // hash not used for this path

	ok := au.RequireAuth(au.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	adminCookie := issueCookie(t, au, admin.ID)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", adminCookie)
	w := httptest.NewRecorder()
	ok.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("admin: %d, want 200", w.Code)
	}

	peon, _ := st.GetUserByUsername("peon")
	peonCookie := issueCookie(t, au, peon.ID)
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("Cookie", peonCookie)
	w2 := httptest.NewRecorder()
	ok.ServeHTTP(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("non-admin: %d, want 403", w2.Code)
	}
}

func issueCookie(t *testing.T, au *Service, userID int64) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	au.IssueSessionCookie(w, r, userID)
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName {
			return CookieName + "=" + c.Value
		}
	}
	t.Fatal("no cookie issued")
	return ""
}
