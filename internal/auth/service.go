// Package auth provides password hashing, session cookies, API tokens and
// HTTP authentication middleware.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"recordaisys/internal/store"
)

// CookieName is the session cookie name used by the web UI.
const CookieName = "recall_session"

// sessionTTL is how long a login session cookie stays valid.
const sessionTTL = 7 * 24 * time.Hour

// ErrUnauthorized is returned when credentials do not match any user.
var ErrUnauthorized = errors.New("unauthorized")

type ctxKey int

const (
	userKey ctxKey = iota
	readOnlyKey
)

// Service issues and verifies credentials against the store.
type Service struct {
	st     *store.Store
	secret []byte
}

// NewService loads (or creates) the persistent signing secret.
func NewService(st *store.Store) (*Service, error) {
	v, err := st.GetMeta("session_secret")
	if err != nil {
		return nil, err
	}
	if v == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		v = hex.EncodeToString(b)
		if err := st.SetMeta("session_secret", v); err != nil {
			return nil, err
		}
	}
	return &Service{st: st, secret: []byte(v)}, nil
}

// HashPassword returns a bcrypt hash of pw.
func HashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CheckPassword reports whether pw matches the stored bcrypt hash.
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// GenerateAPIToken creates a new random token and its SHA-256 hash.
// Only the hash is persisted; the plaintext is shown to the user once.
func GenerateAPIToken() (token, hash string, err error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = "rk_" + base64.RawURLEncoding.EncodeToString(b)
	hash = HashToken(token)
	return token, hash, nil
}

// HashToken computes the stored form of an API token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// AuthenticateToken resolves a bearer token plaintext to its user,
// refreshing last_used_at on success.
func (s *Service) AuthenticateToken(token string) (*store.User, error) {
	if token == "" {
		return nil, ErrUnauthorized
	}
	t, err := s.st.GetAPITokenByHash(HashToken(token))
	if err != nil {
		return nil, ErrUnauthorized
	}
	u, err := s.st.GetUserByID(t.UserID)
	if err != nil {
		return nil, ErrUnauthorized
	}
	_ = s.st.TouchAPIToken(t.ID) // best effort
	return u, nil
}

// IssueSessionCookie signs and sets the login session cookie.
func (s *Service) IssueSessionCookie(w http.ResponseWriter, r *http.Request, userID int64) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    s.signSession(userID, time.Now().Add(sessionTTL)),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
		MaxAge:   int(sessionTTL / time.Second),
	})
}

// ClearSessionCookie expires the login session cookie.
func (s *Service) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func (s *Service) signSession(userID int64, expiry time.Time) string {
	payload := fmt.Sprintf("%d.%d", userID, expiry.Unix())
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) verifySessionToken(token string) (int64, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0, false
	}
	userID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, false
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() > expiry {
		return 0, false
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	got, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return 0, false
	}
	return userID, true
}

// SessionUser resolves the login session cookie to the current user, or nil
// when absent or invalid. Used for UI page routing.
func (s *Service) SessionUser(r *http.Request) *store.User {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return nil
	}
	userID, ok := s.verifySessionToken(c.Value)
	if !ok {
		return nil
	}
	u, err := s.st.GetUserByID(userID)
	if err != nil {
		return nil
	}
	return u
}

// RequireAuth authenticates via Bearer token or session cookie and injects
// the user into the request context. Bearer tokens marked read-only also
// set the read-only flag (see RequireWrite).
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var user *store.User
		readOnly := false
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
			t, err := s.st.GetAPITokenByHash(HashToken(tok))
			if err == nil {
				if u, err := s.st.GetUserByID(t.UserID); err == nil {
					user = u
					readOnly = t.ReadOnly
					_ = s.st.TouchAPIToken(t.ID) // best effort, throttled
				}
			}
		}
		if user == nil {
			if c, err := r.Cookie(CookieName); err == nil {
				if userID, ok := s.verifySessionToken(c.Value); ok {
					user, _ = s.st.GetUserByID(userID)
				}
			}
		}
		if user == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), userKey, user)
		ctx = context.WithValue(ctx, readOnlyKey, readOnly)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireWrite rejects read-only API tokens on mutating endpoints (leak
// containment: a stolen read-only token cannot corrupt or drain data).
// Session-cookie users and full tokens pass. Must be wrapped by RequireAuth.
func (s *Service) RequireWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, _ := r.Context().Value(readOnlyKey).(bool); v {
			http.Error(w, "forbidden: read-only token", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdmin rejects non-admin users. Must be wrapped by RequireAuth.
func (s *Service) RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := UserFrom(r); u == nil || !u.IsAdmin {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// UserFrom returns the authenticated user from the request context.
func UserFrom(r *http.Request) *store.User {
	u, _ := r.Context().Value(userKey).(*store.User)
	return u
}
