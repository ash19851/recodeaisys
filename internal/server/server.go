// Package server implements the recordaisys HTTP API.
package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"recordaisys/internal/auth"
	"recordaisys/internal/store"
)

// Server wires the HTTP routes to the store.
type Server struct {
	st  *store.Store
	au  *auth.Service
	mux *http.ServeMux
}

// New builds the server and registers all routes.
func New(st *store.Store, au *auth.Service) *Server {
	s := &Server{st: st, au: au, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("POST /api/auth/login", s.handleLogin)
	m.HandleFunc("POST /api/auth/logout", s.handleLogout)
	m.Handle("GET /api/auth/me", s.au.RequireAuth(http.HandlerFunc(s.handleMe)))
	m.Handle("POST /api/v1/ingest", s.au.RequireAuth(http.HandlerFunc(s.handleIngest)))
	m.Handle("GET /api/v1/sessions", s.au.RequireAuth(http.HandlerFunc(s.handleListSessions)))
	m.Handle("GET /api/v1/sessions/{id}", s.au.RequireAuth(http.HandlerFunc(s.handleGetSession)))
	m.Handle("POST /api/v1/sessions/{id}/links", s.au.RequireAuth(http.HandlerFunc(s.handleCreateLink)))
	m.Handle("DELETE /api/v1/links/{id}", s.au.RequireAuth(http.HandlerFunc(s.handleDeleteLink)))
	m.Handle("POST /api/v1/users", s.au.RequireAuth(s.au.RequireAdmin(http.HandlerFunc(s.handleCreateUser))))
	m.Handle("GET /api/v1/users", s.au.RequireAuth(s.au.RequireAdmin(http.HandlerFunc(s.handleListUsers))))
	m.Handle("POST /api/v1/tokens", s.au.RequireAuth(http.HandlerFunc(s.handleCreateToken)))
	m.Handle("GET /api/v1/tokens", s.au.RequireAuth(http.HandlerFunc(s.handleListTokens)))
	m.Handle("DELETE /api/v1/tokens/{id}", s.au.RequireAuth(http.HandlerFunc(s.handleDeleteToken)))
	s.mountDist()
	s.mountUI()
}

// Handler returns the root handler with panic recovery.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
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
