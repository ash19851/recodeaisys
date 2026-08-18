// Package server implements the recordaisys HTTP API.
package server

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"recordaisys/internal/auth"
	"recordaisys/internal/store"
)

// Server wires the HTTP routes to the store.
type Server struct {
	st    *store.Store
	au    *auth.Service
	mux   *http.ServeMux
	login *loginLimiter
	// selfExe is the server's own binary captured at startup; keeping the fd
	// open pins the inode so /dl/recall keeps working even when the on-disk
	// binary is replaced or deleted after start. Nil when unreadable at
	// startup (handleDownload then retries lazily).
	selfExe  *os.File
	selfSize int64
}

// New builds the server and registers all routes.
func New(st *store.Store, au *auth.Service) *Server {
	s := &Server{st: st, au: au, mux: http.NewServeMux(), login: newLoginLimiter(10, time.Minute)}
	s.routes()
	return s
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("POST /api/auth/login", s.handleLogin)
	m.HandleFunc("POST /api/auth/logout", s.handleLogout)
	m.Handle("GET /api/auth/me", s.au.RequireAuth(http.HandlerFunc(s.handleMe)))
	// Read-only tokens may query (GET) but never write: mutating endpoints
	// are additionally wrapped in RequireWrite.
	m.Handle("POST /api/v1/ingest", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleIngest))))
	m.Handle("GET /api/v1/sessions", s.au.RequireAuth(http.HandlerFunc(s.handleListSessions)))
	m.Handle("GET /api/v1/projects", s.au.RequireAuth(http.HandlerFunc(s.handleListProjects)))
	m.Handle("GET /api/v1/sessions/{id}", s.au.RequireAuth(http.HandlerFunc(s.handleGetSession)))
	m.Handle("POST /api/v1/sessions/{id}/task", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleSetTask))))
	m.Handle("POST /api/v1/sessions/{id}/title", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleSetTitle))))
	m.Handle("POST /api/v1/tasks/rename", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleRenameTask))))
	m.Handle("GET /api/v1/tasks/{label}/transcript", s.au.RequireAuth(http.HandlerFunc(s.handleTaskTranscript)))
	m.Handle("GET /api/v1/sessions/{id}/links", s.au.RequireAuth(http.HandlerFunc(s.handleListLinks)))
	m.Handle("POST /api/v1/sessions/{id}/links", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleCreateLink))))
	m.Handle("DELETE /api/v1/links/{id}", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleDeleteLink))))
	m.Handle("DELETE /api/v1/sessions/{id}", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleDeleteSession))))
	m.Handle("POST /api/v1/prune", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handlePrune))))
	m.Handle("POST /api/v1/users", s.au.RequireAuth(s.au.RequireAdmin(http.HandlerFunc(s.handleCreateUser))))
	m.Handle("GET /api/v1/users", s.au.RequireAuth(s.au.RequireAdmin(http.HandlerFunc(s.handleListUsers))))
	m.Handle("POST /api/v1/tokens", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleCreateToken))))
	m.Handle("GET /api/v1/tokens", s.au.RequireAuth(http.HandlerFunc(s.handleListTokens)))
	m.Handle("DELETE /api/v1/tokens/{id}", s.au.RequireAuth(s.au.RequireWrite(http.HandlerFunc(s.handleDeleteToken))))
	m.HandleFunc("GET /healthz", s.handleHealthz)
	s.mountDist()
	s.mountUI()
}

// handleHealthz serves an unauthenticated liveness probe that also checks
// DB connectivity (SELECT 1 via Ping).
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if err := s.st.Ping(); err != nil {
		http.Error(w, "db unreachable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok"))
}

// loginLimiter is a fixed-window per-IP rate limiter for the login
// endpoint (in-memory; resets when the server restarts, which is
// acceptable for brute-force slowing on a self-hosted instance).
type loginLimiter struct {
	mu      sync.Mutex
	window  time.Time
	limit   int
	perDur  time.Duration
	hits    map[string]int
	lastHit time.Time
}

func newLoginLimiter(limit int, per time.Duration) *loginLimiter {
	return &loginLimiter{limit: limit, perDur: per, hits: map[string]int{}}
}

// allow records one attempt from ip and reports whether it is within the
// limit. Each new window resets all counters.
func (l *loginLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !l.window.IsZero() && now.Sub(l.window) >= l.perDur {
		l.hits = map[string]int{}
		l.window = now
	}
	if l.window.IsZero() {
		l.window = now
	}
	l.hits[ip]++
	l.lastHit = now
	return l.hits[ip] <= l.limit
}

// clientIP extracts the remote address host part. It deliberately ignores
// X-Forwarded-For: with an untrusted proxy chain that header is trivially
// spoofable, and the limiter only needs a stable per-client key.
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// Handler returns the root handler with security headers on every response
// (UI and API), request logging, and panic recovery.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic: %v\n%s", rec, debug.Stack())
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		s.mux.ServeHTTP(w, r)
	})
}

const maxBodyBytes = 32 << 20

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }
