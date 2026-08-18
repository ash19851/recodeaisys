package server

import (
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"recordaisys/internal/auth"
	"recordaisys/internal/store"
)

// ---- JSON DTOs ----

type snippetJSON struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
}

type sessionJSON struct {
	ID                int64  `json:"id"`
	Agent             string `json:"agent"`
	ExternalSessionID string `json:"external_session_id"`
	Title             string `json:"title"`
	Cwd               string `json:"cwd"`
	RepoURL           string `json:"repo_url"`
	Task              string `json:"task"`
	StartedAt         string `json:"started_at"`
	UpdatedAt         string `json:"updated_at"`
	IsFinal           bool   `json:"is_final"`
	MessageCount      int64  `json:"message_count"`
	LatestCommit      string `json:"latest_commit,omitempty"`
	TaskCount         int64  `json:"task_count,omitempty"`
	LinkedRepos       []string `json:"linked_repos,omitempty"`
	Snippets          []snippetJSON `json:"snippets,omitempty"`
}

type messageJSON struct {
	Seq               int64   `json:"seq"`
	ExternalMessageID *string `json:"external_message_id"`
	Role              string  `json:"role"`
	Content           string  `json:"content"`
	ToolName          *string `json:"tool_name"`
	CreatedAt         string  `json:"created_at"`
}

type gitLinkJSON struct {
	ID         int64   `json:"id"`
	RepoURL    string  `json:"repo_url"`
	CommitHash string  `json:"commit_hash"`
	Note       *string `json:"note"`
	CreatedBy  string  `json:"created_by"`
	CreatedAt  string  `json:"created_at"`
}

type tokenJSON struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	ReadOnly   bool    `json:"read_only"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
}

func toSessionJSON(s *store.Session) sessionJSON {
	out := sessionJSON{
		ID: s.ID, Agent: s.Agent, ExternalSessionID: s.ExternalSessionID,
		Title: s.Title, Cwd: s.Cwd, RepoURL: s.RepoURL, Task: s.Task,
		StartedAt: s.StartedAt, UpdatedAt: s.UpdatedAt, IsFinal: s.IsFinal,
		MessageCount: s.MessageCount, LatestCommit: s.LatestCommit, TaskCount: s.TaskCount,
		LinkedRepos: s.LinkedRepos,
	}
	for _, sn := range s.Snippets {
		out.Snippets = append(out.Snippets, snippetJSON{Seq: sn.Seq, Text: sn.Text})
	}
	return out
}

func toMessageJSON(m *store.Message) messageJSON {
	return messageJSON{
		Seq: m.Seq, ExternalMessageID: m.ExternalMessageID, Role: m.Role,
		Content: m.Content, ToolName: m.ToolName, CreatedAt: m.CreatedAt,
	}
}

func toGitLinkJSON(l *store.GitLink) gitLinkJSON {
	return gitLinkJSON{
		ID: l.ID, RepoURL: l.RepoURL, CommitHash: l.CommitHash,
		Note: l.Note, CreatedBy: l.CreatedBy, CreatedAt: l.CreatedAt,
	}
}

func toTokenJSON(t *store.APIToken) tokenJSON {
	return tokenJSON{ID: t.ID, Name: t.Name, ReadOnly: t.ReadOnly, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt}
}

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ---- handlers ----

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.login.allow(ip) {
		log.Printf("login rate-limited from %s", ip)
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a minute")
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := s.st.GetUserByUsername(req.Username)
	if err != nil || u == nil || !auth.CheckPassword(u.PasswordBcrypt, req.Password) {
		log.Printf("login failed for %q from %s", req.Username, ip)
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	s.au.IssueSessionCookie(w, r, u.ID)
	log.Printf("login ok for %q from %s", req.Username, ip)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "username": u.Username, "is_admin": u.IsAdmin,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.au.ClearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "username": u.Username, "is_admin": u.IsAdmin,
	})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.st.ListUsers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		out = append(out, map[string]any{
			"id": u.ID, "username": u.Username, "is_admin": u.IsAdmin, "created_at": u.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

var validRoles = map[string]bool{
	"user": true, "assistant": true, "tool_call": true, "tool_result": true, "system": true,
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	var req struct {
		Agent             string `json:"agent"`
		ExternalSessionID string `json:"external_session_id"`
		Title             string `json:"title"`
		Cwd               string `json:"cwd"`
		Task              string `json:"task"`
		StartedAt         string `json:"started_at"`
		Final             bool   `json:"final"`
		RepoURL           string `json:"repo_url"`
		HeadCommit        string `json:"head_commit"`
		// Project comes from a .recall.toml marker (see collect.EnrichPayload):
		// it backs repo_url when empty, and otherwise adds a commit-less
		// git_links membership row for logical projects spanning repos.
		Project   string `json:"project"`
		NewCommits []struct {
			RepoURL    string `json:"repo_url"`
			CommitHash string `json:"commit_hash"`
		} `json:"new_commits"`
		Messages []struct {
			Seq               int64   `json:"seq"`
			ExternalMessageID *string `json:"external_message_id"`
			Role              string  `json:"role"`
			Content           string  `json:"content"`
			ToolName          *string `json:"tool_name"`
			CreatedAt         string  `json:"created_at"`
		} `json:"messages"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Agent == "" || req.ExternalSessionID == "" {
		writeError(w, http.StatusBadRequest, "agent and external_session_id are required")
		return
	}
	for _, m := range req.Messages {
		if !validRoles[m.Role] {
			log.Printf("ingest rejected: agent=%q session=%q user=%d: invalid message role %q",
				req.Agent, req.ExternalSessionID, u.ID, m.Role)
			writeError(w, http.StatusBadRequest, "invalid message role: "+m.Role)
			return
		}
		if m.Seq < 1 {
			log.Printf("ingest rejected: agent=%q session=%q user=%d: message seq %d < 1",
				req.Agent, req.ExternalSessionID, u.ID, m.Seq)
			writeError(w, http.StatusBadRequest, "message seq must be >= 1")
			return
		}
	}

	repo := req.RepoURL
	if repo == "" {
		repo = req.Project
	}
	in := store.IngestInput{
		Session: store.SessionUpsert{
			UserID:            u.ID,
			Agent:             req.Agent,
			ExternalSessionID: req.ExternalSessionID,
			Title:             req.Title,
			Cwd:               req.Cwd,
			RepoURL:           repo,
			Task:              req.Task,
			StartedAt:         req.StartedAt,
			Final:             req.Final,
		},
	}
	if repo != "" && req.HeadCommit != "" {
		in.Links = append(in.Links, store.LinkInput{RepoURL: repo, CommitHash: req.HeadCommit})
	}
	if req.Project != "" && req.Project != repo {
		// Commit-less link: logical-project membership only.
		in.Links = append(in.Links, store.LinkInput{RepoURL: req.Project})
	}
	for _, c := range req.NewCommits {
		if c.RepoURL == "" || c.CommitHash == "" {
			writeError(w, http.StatusBadRequest, "new_commits entries need repo_url and commit_hash")
			return
		}
		in.Links = append(in.Links, store.LinkInput{RepoURL: c.RepoURL, CommitHash: c.CommitHash})
	}
	for _, m := range req.Messages {
		in.Messages = append(in.Messages, store.Message{
			Seq: m.Seq, ExternalMessageID: m.ExternalMessageID, Role: m.Role,
			Content: m.Content, ToolName: m.ToolName, CreatedAt: m.CreatedAt,
		})
	}

	sessionID, stats, err := s.st.Ingest(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ingest failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":          sessionID,
		"messages_inserted":   stats.Inserted,
		"messages_updated":    stats.Updated,
		"messages_conflicted": stats.Conflicted,
	})
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	q := r.URL.Query()
	f := store.SessionFilter{
		UserID: u.ID,
		Repo:   q.Get("repo"),
		Commit: q.Get("commit"),
		Agent:  q.Get("agent"),
		Task:   q.Get("task"),
		Query:  q.Get("q"),
	}
	for name, dst := range map[string]*string{"from": &f.From, "to": &f.To} {
		v := q.Get(name)
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, name+" must be RFC3339")
			return
		}
		*dst = t.UTC().Format(time.RFC3339)
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		f.Limit = n
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid offset")
			return
		}
		f.Offset = n
	}
	// Invalid sort/order values silently fall back to the defaults
	// (updated_at desc) — the store white-lists them anyway.
	f.Sort = q.Get("sort")
	f.Order = q.Get("order")

	sessions, total, err := s.st.ListSessions(f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	out := make([]sessionJSON, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, toSessionJSON(sess))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out, "total": total})
}

// handleListProjects serves GET /api/v1/projects: the repo-grouped view of
// the current user's sessions (repo_url, session count, last activity).
func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	projects, err := s.st.ListProjects(u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	out := make([]map[string]any, 0, len(projects))
	for _, p := range projects {
		out = append(out, map[string]any{
			"repo_url":      p.RepoURL,
			"session_count": p.SessionCount,
			"last_activity": p.LastActivity,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	sess, err := s.st.GetSession(id, u.ID)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	// The detail endpoint fills message_count separately (GetSession does
	// not carry it).
	if n, err := s.st.CountMessages(sess.ID); err == nil {
		sess.MessageCount = n
	}
	// Transcript paging (long sessions render in batches): from_seq is the
	// exclusive upper seq bound ("load earlier"), limit the page size.
	// Without either parameter the full transcript is returned (compat).
	fromSeq := int64(0)
	limit := 0
	if v := r.URL.Query().Get("from_seq"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid from_seq")
			return
		}
		fromSeq = n
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 5000 {
			writeError(w, http.StatusBadRequest, "invalid limit (1-5000)")
			return
		}
		limit = n
	}
	var msgs []*store.Message
	if fromSeq > 0 || limit > 0 {
		msgs, err = s.st.ListMessagesBefore(sess.ID, fromSeq, limit)
	} else {
		msgs, err = s.st.ListMessages(sess.ID)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	links, err := s.st.ListGitLinks(sess.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	msgsOut := make([]messageJSON, 0, len(msgs))
	for _, m := range msgs {
		msgsOut = append(msgsOut, toMessageJSON(m))
	}
	linksOut := make([]gitLinkJSON, 0, len(links))
	for _, l := range links {
		linksOut = append(linksOut, toGitLinkJSON(l))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session":   toSessionJSON(sess),
		"messages":  msgsOut,
		"git_links": linksOut,
	})
}

// handleSetTask serves POST /api/v1/sessions/{id}/task {task}: the manual
// side of task grouping — link sessions together by giving them the same
// label, or unlink by clearing it (empty string, unlike ingest upsert where
// empty never overwrites).
func (s *Server) handleSetTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	var req struct {
		Task string `json:"task"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.st.SetSessionTask(id, u.ID, req.Task); isNotFound(err) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "update failed")
		return
	}
	sess, err := s.st.GetSession(id, u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": toSessionJSON(sess)})
}

// handleRenameTask serves POST /api/v1/tasks/rename {from, to}: renames a
// task label across the caller's sessions (empty `to` dissolves the group —
// every member's label is cleared). A missing `from` is not an error: the
// response reports updated=0.
func (s *Server) handleRenameTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.From == "" {
		writeError(w, http.StatusBadRequest, "from is required")
		return
	}
	n, err := s.st.RenameTask(u.ID, req.From, req.To)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rename failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": n})
}

type taskEntryJSON struct {
	SessionID    int64   `json:"session_id"`
	Agent        string  `json:"agent"`
	SessionTitle string  `json:"session_title"`
	Seq          int64   `json:"seq"`
	Role         string  `json:"role"`
	Content      string  `json:"content"`
	ToolName     *string `json:"tool_name"`
	CreatedAt    string  `json:"created_at"`
}

// handleTaskTranscript serves GET /api/v1/tasks/{label}/transcript: the
// group's sessions plus all its messages merged into one cross-session
// timeline (read endpoint). The label arrives percent-encoded in the path
// and is unescaped here so spaces/slashes ride along.
func (s *Server) handleTaskTranscript(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	label, err := url.PathUnescape(r.PathValue("label"))
	if err != nil || label == "" {
		writeError(w, http.StatusBadRequest, "invalid task label")
		return
	}
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = n
	}
	sessions, entries, err := s.st.ListTaskTranscript(u.ID, label, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	sessionsOut := make([]sessionJSON, 0, len(sessions))
	for _, sess := range sessions {
		sessionsOut = append(sessionsOut, toSessionJSON(sess))
	}
	entriesOut := make([]taskEntryJSON, 0, len(entries))
	for _, e := range entries {
		entriesOut = append(entriesOut, taskEntryJSON{
			SessionID: e.SessionID, Agent: e.Agent, SessionTitle: e.SessionTitle,
			Seq: e.Seq, Role: e.Role, Content: e.Content, ToolName: e.ToolName, CreatedAt: e.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessionsOut, "entries": entriesOut})
}

// handleSetTitle serves POST /api/v1/sessions/{id}/title {title}: renames
// the session (empty title allowed — the list shows "(无标题)"); same shape
// as handleSetTask.
func (s *Server) handleSetTitle(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	var req struct {
		Title string `json:"title"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.st.SetSessionTitle(id, u.ID, req.Title); isNotFound(err) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "update failed")
		return
	}
	sess, err := s.st.GetSession(id, u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": toSessionJSON(sess)})
}

// handleDeleteSession serves DELETE /api/v1/sessions/{id}: removes the
// session and all its messages/links (retention management, item 15).
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if err := s.st.DeleteSession(id, u.ID); isNotFound(err) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePrune serves POST /api/v1/prune {before}: deletes the caller's
// sessions not updated since `before`, cascading, and reports the count.
func (s *Server) handlePrune(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	var req struct {
		Before string `json:"before"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Before == "" {
		writeError(w, http.StatusBadRequest, "before is required (RFC3339)")
		return
	}
	t, err := time.Parse(time.RFC3339, req.Before)
	if err != nil {
		writeError(w, http.StatusBadRequest, "before must be RFC3339")
		return
	}
	n, err := s.st.PruneSessions(u.ID, t.UTC().Format(time.RFC3339))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "prune failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions_deleted": n})
}

// handleListLinks serves GET /api/v1/sessions/{id}/links — the links of a
// session without its transcript, so link add/delete refreshes stay cheap.
func (s *Server) handleListLinks(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	sess, err := s.st.GetSession(id, u.ID)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	links, err := s.st.ListGitLinks(sess.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	linksOut := make([]gitLinkJSON, 0, len(links))
	for _, l := range links {
		linksOut = append(linksOut, toGitLinkJSON(l))
	}
	writeJSON(w, http.StatusOK, map[string]any{"git_links": linksOut})
}

func (s *Server) handleCreateLink(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if _, err := s.st.GetSession(id, u.ID); isNotFound(err) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	var req struct {
		RepoURL    string  `json:"repo_url"`
		CommitHash string  `json:"commit_hash"`
		Note       *string `json:"note"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// commit_hash is optional: an empty hash means "this session belongs to
	// the project" — manual grouping for work that was never committed
	// (e.g. a subprocess scratch dir). Such links count for project
	// membership and the repo filter but never match commit filters.
	if req.RepoURL == "" {
		writeError(w, http.StatusBadRequest, "repo_url is required")
		return
	}
	link, created, err := s.st.AddGitLink(id, req.RepoURL, req.CommitHash, req.Note, "manual")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "insert failed")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, toGitLinkJSON(link))
}

func (s *Server) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid link id")
		return
	}
	if err := s.st.DeleteGitLink(id, u.ID); isNotFound(err) {
		writeError(w, http.StatusNotFound, "link not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		IsAdmin  bool   `json:"is_admin"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "username and password are required")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "hash failed")
		return
	}
	u, err := s.st.CreateUser(req.Username, hash, req.IsAdmin)
	if err == store.ErrConflict {
		writeError(w, http.StatusConflict, "username already taken")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "insert failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": u.ID, "username": u.Username, "is_admin": u.IsAdmin,
	})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	var req struct {
		Name     string `json:"name"`
		ReadOnly bool   `json:"read_only"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Name == "" {
		req.Name = "default"
	}
	token, hash, err := auth.GenerateAPIToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token generation failed")
		return
	}
	t, err := s.st.CreateAPITokenFlag(u.ID, req.Name, hash, req.ReadOnly)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "insert failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": t.ID, "name": t.Name, "read_only": t.ReadOnly, "token": token, "created_at": t.CreatedAt,
	})
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	tokens, err := s.st.ListAPITokens(u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	out := make([]tokenJSON, 0, len(tokens))
	for _, t := range tokens {
		out = append(out, toTokenJSON(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r)
	id, ok := pathID(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid token id")
		return
	}
	if err := s.st.DeleteAPIToken(u.ID, id); isNotFound(err) {
		writeError(w, http.StatusNotFound, "token not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
