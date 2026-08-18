package server

import (
	"net/http"
	"path"

	"recordaisys/web"
)

// mountUI registers the embedded web pages and static assets. Pages need a
// login session; assets are public.
func (s *Server) mountUI() {
	s.mux.HandleFunc("GET /{$}", s.page("index.html"))
	s.mux.HandleFunc("GET /login", s.page("login.html"))
	s.mux.HandleFunc("GET /session", s.page("session.html"))
	s.mux.HandleFunc("GET /tokens", s.page("tokens.html"))
	s.mux.HandleFunc("GET /users", s.page("users.html"))
	s.mux.HandleFunc("GET /projects", s.page("projects.html"))
	s.mux.HandleFunc("GET /task", s.page("task.html"))
	s.mux.HandleFunc("GET /app.js", s.asset("app.js"))
	s.mux.HandleFunc("GET /style.css", s.asset("style.css"))
}

// page serves an embedded UI page. Pages requiring a session redirect to
// /login; the login page bounces signed-in users to /; the admin users page
// bounces non-admins to /.
func (s *Server) page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.au.SessionUser(r)
		switch {
		case name == "login.html" && u != nil:
			http.Redirect(w, r, "/", http.StatusFound)
			return
		case name != "login.html" && u == nil:
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		case name == "users.html" && !u.IsAdmin:
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		writeAsset(w, name)
	}
}

func (s *Server) asset(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeAsset(w, name) }
}

func writeAsset(w http.ResponseWriter, name string) {
	b, err := web.FS.ReadFile(name)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", assetType(name))
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func assetType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	default:
		return "application/octet-stream"
	}
}
