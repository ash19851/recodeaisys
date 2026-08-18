package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"recordaisys/internal/gitlink"
)

// Snippet is one FTS match excerpt of a session, wrapped in the snippet
// markers \x01 (start) and \x02 (end). The markers are control characters
// that never appear in ordinary content; the frontend HTML-escapes the whole
// text first and only then substitutes the markers for highlight tags, so
// no requester-influenced markup can be injected.
type Snippet struct {
	Seq  int64
	Text string
}

// Session is one recorded agent conversation.
type Session struct {
	ID                int64
	UserID            int64
	Agent             string
	ExternalSessionID string
	Title             string
	Cwd               string
	RepoURL           string
	Task              string
	StartedAt         string
	UpdatedAt         string
	IsFinal           bool
	LatestCommit      string    // most recent git_links commit_hash (by created_at)
	MessageCount      int64     // messages of this session
	TaskCount         int64     // sessions sharing this task label (list view; 0 when task is empty)
	LinkedRepos       []string  // repos named by git_links (list view); may extend beyond RepoURL
	Snippets          []Snippet // FTS match excerpts; only set when Query != ""
}

// SessionUpsert identifies and populates a session row. The session is keyed
// by (UserID, Agent, ExternalSessionID); empty fields do not overwrite
// previously stored values on conflict.
type SessionUpsert struct {
	UserID            int64
	Agent             string
	ExternalSessionID string
	Title             string
	Cwd               string
	RepoURL           string
	Task              string
	StartedAt         string
	Final             bool
}

// LinkInput is a repo/commit pair reported by ingest. CommitHash may be
// empty: a commit-less link marks logical-project membership only.
type LinkInput struct {
	RepoURL    string
	CommitHash string
}

// IngestInput is one incremental ingest batch.
type IngestInput struct {
	Session  SessionUpsert
	Links    []LinkInput
	Messages []Message
}

// UpsertSession creates or updates a session and returns its id.
func (s *Store) UpsertSession(u SessionUpsert) (int64, error) {
	return s.upsertSession(s.db, u)
}

func (s *Store) upsertSession(q queryer, u SessionUpsert) (int64, error) {
	u.RepoURL = gitlink.NormalizeRepoURL(u.RepoURL)
	now := nowRFC3339()
	started := normTimeOpt(u.StartedAt)
	var id int64
	err := q.QueryRow(`
		INSERT INTO sessions(user_id, agent, external_session_id, title, cwd, repo_url, task, started_at, updated_at, is_final)
		VALUES(?, ?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), ?), ?, ?)
		ON CONFLICT(user_id, agent, external_session_id) DO UPDATE SET
			title      = COALESCE(NULLIF(excluded.title, ''), sessions.title),
			cwd        = COALESCE(NULLIF(excluded.cwd, ''), sessions.cwd),
			repo_url   = COALESCE(NULLIF(excluded.repo_url, ''), sessions.repo_url),
			task       = COALESCE(NULLIF(excluded.task, ''), sessions.task),
			started_at = CASE WHEN ? <> '' THEN excluded.started_at ELSE sessions.started_at END,
			updated_at = excluded.updated_at,
			is_final   = sessions.is_final OR excluded.is_final
		RETURNING id`,
		u.UserID, u.Agent, u.ExternalSessionID, u.Title, u.Cwd, u.RepoURL, u.Task,
		started, now, now, u.Final, started).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert session: %w", err)
	}
	return id, nil
}

// GetSession returns a session owned by userID, or ErrNotFound.
func (s *Store) GetSession(id, userID int64) (*Session, error) {
	return scanSession(s.db.QueryRow(
		`SELECT id, user_id, agent, external_session_id, title, cwd, repo_url, task, started_at, updated_at, is_final
		 FROM sessions WHERE id = ? AND user_id = ?`, id, userID))
}

func scanSession(row *sql.Row) (*Session, error) {
	var v Session
	err := row.Scan(&v.ID, &v.UserID, &v.Agent, &v.ExternalSessionID, &v.Title, &v.Cwd,
		&v.RepoURL, &v.Task, &v.StartedAt, &v.UpdatedAt, &v.IsFinal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// SessionFilter narrows ListSessions. All fields optional except UserID.
// From/To bound started_at inclusively; results sort by updated_at desc
// unless Sort/Order say otherwise (invalid values fall back to the default).
type SessionFilter struct {
	UserID int64
	Repo   string // exact repo_url match (also matched against git_links)
	Commit string // commit_hash prefix match
	Agent  string // exact agent match
	Task   string // exact task label match
	Query  string // FTS phrase over message content
	From   string // RFC3339, inclusive lower bound on started_at
	To     string // RFC3339, inclusive upper bound on started_at
	Sort   string // "updated_at" (default) or "started_at"
	Order  string // "desc" (default) or "asc"
	Limit  int
	Offset int
}

const (
	defaultLimit = 50
	maxLimit     = 200
)

// ListSessions returns sessions matching the filter ordered by updated_at
// descending, plus the total number of matching sessions.
func (s *Store) ListSessions(f SessionFilter) ([]*Session, int, error) {
	if f.Limit <= 0 {
		f.Limit = defaultLimit
	}
	if f.Limit > maxLimit {
		f.Limit = maxLimit
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	var sb strings.Builder
	var args []any
	sb.WriteString(` FROM sessions s`)
	if f.Commit != "" {
		sb.WriteString(` JOIN git_links gl ON gl.session_id = s.id`)
	}
	sb.WriteString(` WHERE s.user_id = ?`)
	args = append(args, f.UserID)
	if f.Commit != "" {
		sb.WriteString(` AND gl.commit_hash LIKE ? ESCAPE '\'`)
		args = append(args, escapeLike(f.Commit)+"%")
	}
	if f.Repo != "" {
		repo := gitlink.NormalizeRepoURL(f.Repo)
		// A session's repo can live in git_links only (multi-repo sessions,
		// manual links), so the filter matches both fields.
		sb.WriteString(` AND (s.repo_url = ? OR EXISTS(
			SELECT 1 FROM git_links gl2 WHERE gl2.session_id = s.id AND gl2.repo_url = ?))`)
		args = append(args, repo, repo)
	}
	if f.Agent != "" {
		sb.WriteString(` AND s.agent = ?`)
		args = append(args, f.Agent)
	}
	if f.Task != "" {
		sb.WriteString(` AND s.task = ?`)
		args = append(args, f.Task)
	}
	if f.From != "" {
		sb.WriteString(` AND s.started_at >= ?`)
		args = append(args, f.From)
	}
	if f.To != "" {
		sb.WriteString(` AND s.started_at <= ?`)
		args = append(args, f.To)
	}
	if f.Query != "" {
		if utf8.RuneCountInString(f.Query) < 3 {
			// Trigram FTS cannot index fewer than 3 runes, and 2-char words
			// are common in Chinese. Degrade to a LIKE substring scan (fine
			// at single-user data volumes) so "明明有却搜不到" goes away.
			sb.WriteString(` AND EXISTS(
				SELECT 1 FROM messages m2
				WHERE m2.session_id = s.id AND m2.content LIKE ? ESCAPE '\')`)
			args = append(args, "%"+escapeLike(f.Query)+"%")
		} else {
			sb.WriteString(` AND s.id IN (
				SELECT session_id FROM messages
				WHERE id IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?))`)
			args = append(args, ftsPhrase(f.Query))
		}
	}

	var total int
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT s.id)`+sb.String(), args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count sessions: %w", err)
	}

	listSQL := `SELECT DISTINCT s.id, s.user_id, s.agent, s.external_session_id, s.title, s.cwd, s.repo_url, s.task, s.started_at, s.updated_at, s.is_final,
		COALESCE((SELECT gl.commit_hash FROM git_links gl WHERE gl.session_id = s.id AND gl.commit_hash <> '' ORDER BY gl.created_at DESC, gl.id DESC LIMIT 1), ''),
		(SELECT COUNT(*) FROM messages mc WHERE mc.session_id = s.id),
		(SELECT COUNT(*) FROM sessions st WHERE st.user_id = s.user_id AND st.task = s.task AND s.task <> '')` +
		sb.String() + ` ` + orderClause(f) + ` LIMIT ? OFFSET ?`
	rows, err := s.db.Query(listSQL, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		var v Session
		if err := rows.Scan(&v.ID, &v.UserID, &v.Agent, &v.ExternalSessionID, &v.Title, &v.Cwd,
			&v.RepoURL, &v.Task, &v.StartedAt, &v.UpdatedAt, &v.IsFinal, &v.LatestCommit, &v.MessageCount, &v.TaskCount); err != nil {
			return nil, 0, err
		}
		out = append(out, &v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) > 0 {
		if err := s.fillLinkedRepos(out); err != nil {
			return nil, 0, err
		}
	}
	if f.Query != "" && len(out) > 0 {
		if err := s.fillSnippets(out, f.Query); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// fillLinkedRepos attaches the repos named by each session's git_links
// (sorted, deduped) so list rows can show project membership that lives
// only in git_links — e.g. manual project-only links on sessions whose
// main repo_url is empty.
func (s *Store) fillLinkedRepos(sessions []*Session) error {
	ids := make([]int64, len(sessions))
	byID := make(map[int64]*Session, len(sessions))
	for i, sess := range sessions {
		ids[i] = sess.ID
		byID[sess.ID] = sess
	}
	var sb strings.Builder
	sb.WriteString(`SELECT session_id, repo_url FROM git_links WHERE repo_url <> '' AND session_id IN (`)
	args := make([]any, 0, len(ids))
	for i, id := range ids {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteByte('?')
		args = append(args, id)
	}
	sb.WriteByte(')')
	rows, err := s.db.Query(sb.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := make(map[int64]map[string]bool, len(sessions))
	for rows.Next() {
		var sid int64
		var repo string
		if err := rows.Scan(&sid, &repo); err != nil {
			return err
		}
		if seen[sid] == nil {
			seen[sid] = map[string]bool{}
		}
		if seen[sid][repo] {
			continue
		}
		seen[sid][repo] = true
		sess := byID[sid]
		sess.LinkedRepos = append(sess.LinkedRepos, repo)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, sess := range sessions {
		sort.Strings(sess.LinkedRepos)
	}
	return nil
}

// fillSnippets attaches up to three match excerpts to each session. The
// FTS path uses SQLite's snippet() with \x01/\x02 as highlight markers (see
// Snippet). Short queries (< 3 runes) run on the LIKE fallback where
// snippet() is unavailable; excerpts are built in Go around the first
// case-insensitive hit instead — the excerpt builder is literal, so a query
// containing SQL wildcards may match rows whose excerpt is then omitted
// (session still listed, just without a snippet).
func (s *Store) fillSnippets(sessions []*Session, query string) error {
	if utf8.RuneCountInString(query) < 3 {
		return s.fillSnippetsLike(sessions, query)
	}
	return s.fillSnippetsFTS(sessions, query)
}

// fillSnippetsFTS is the snippet() path; snippet() must live in the same
// query block as the MATCH (window-function wrappers are rejected), so the
// per-session cap of three is applied in Go. Excerpts are ordered by seq.
func (s *Store) fillSnippetsFTS(sessions []*Session, query string) error {
	placeholders := make([]string, len(sessions))
	args := make([]any, 0, len(sessions)+1)
	args = append(args, ftsPhrase(query)) // matches the leading MATCH ? in the SQL
	for i, sess := range sessions {
		placeholders[i] = "?"
		args = append(args, sess.ID)
	}
	rows, err := s.db.Query(`
		SELECT m.session_id, m.seq, snippet(messages_fts, 0, char(1), char(2), '…', 16)
		FROM messages_fts JOIN messages m ON m.id = messages_fts.rowid
		WHERE messages_fts MATCH ? AND m.session_id IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY m.session_id, m.seq`, args...)
	if err != nil {
		return fmt.Errorf("fetch snippets: %w", err)
	}
	defer rows.Close()
	return scanSnippets(rows, sessions)
}

// fillSnippetsLike serves the short-query path: fetch the matching messages
// with the same LIKE predicate the filter used and excerpt them in Go.
func (s *Store) fillSnippetsLike(sessions []*Session, query string) error {
	placeholders := make([]string, len(sessions))
	args := make([]any, 0, len(sessions)+1)
	args = append(args, "%"+escapeLike(query)+"%") // matches the leading LIKE ? in the SQL
	for i, sess := range sessions {
		placeholders[i] = "?"
		args = append(args, sess.ID)
	}
	rows, err := s.db.Query(`
		SELECT m.session_id, m.seq, m.content
		FROM messages m
		WHERE m.content LIKE ? ESCAPE '\' AND m.session_id IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY m.session_id, m.seq`, args...)
	if err != nil {
		return fmt.Errorf("fetch like snippets: %w", err)
	}
	defer rows.Close()
	byID := make(map[int64]*Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	for rows.Next() {
		var sid int64
		var seq int64
		var content string
		if err := rows.Scan(&sid, &seq, &content); err != nil {
			return err
		}
		sess := byID[sid]
		if sess == nil || len(sess.Snippets) >= 3 {
			continue
		}
		if text, ok := likeSnippet(content, query); ok {
			sess.Snippets = append(sess.Snippets, Snippet{Seq: seq, Text: text})
		}
	}
	return rows.Err()
}

func scanSnippets(rows *sql.Rows, sessions []*Session) error {
	byID := make(map[int64]*Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	for rows.Next() {
		var sid int64
		var sn Snippet
		if err := rows.Scan(&sid, &sn.Seq, &sn.Text); err != nil {
			return err
		}
		if sess := byID[sid]; sess != nil && len(sess.Snippets) < 3 {
			sess.Snippets = append(sess.Snippets, sn)
		}
	}
	return rows.Err()
}

// likeSnippet builds a short excerpt around the first case-insensitive
// occurrence of query in content, wrapping the hit in the \x01/\x02
// markers. Matching mirrors SQL LIKE's ASCII case folding; if Unicode case
// folding changes byte lengths (exotic), the excerpt is skipped rather than
// risking misaligned markers.
func likeSnippet(content, query string) (string, bool) {
	i := strings.Index(content, query)
	if i < 0 {
		lc, lq := strings.ToLower(content), strings.ToLower(query)
		if len(lc) != len(content) {
			return "", false
		}
		if i = strings.Index(lc, lq); i < 0 {
			return "", false
		}
	}
	hitEnd := i + len(query)
	start := i - 48
	if start < 0 {
		start = 0
	}
	end := hitEnd + 48
	if end > len(content) {
		end = len(content)
	}
	// Clamp to rune boundaries so we never slice mid-character.
	for start > 0 && (content[start]&0xC0) == 0x80 {
		start--
	}
	for end < len(content) && (content[end]&0xC0) == 0x80 {
		end++
	}
	if hitEnd > end {
		hitEnd = end
	}
	pre, post := "", ""
	if start > 0 {
		pre = "…"
	}
	if end < len(content) {
		post = "…"
	}
	return pre + content[start:i] + "\x01" + content[i:hitEnd] + "\x02" + content[hitEnd:end] + post, true
}

// SetSessionTask sets (or clears, when task is empty) the task label of a
// session owned by userID — the manual side of task grouping, used by the
// web UI to link sessions together. Returns ErrNotFound when the session
// does not exist or belongs to another user.
func (s *Store) SetSessionTask(id, userID int64, task string) error {
	res, err := s.db.Exec(`UPDATE sessions SET task = ? WHERE id = ? AND user_id = ?`, task, id, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameTask renames a task label across the user's sessions and returns
// how many rows changed. An empty `to` clears the label — the group is
// dissolved, every member loses its tag. A missing `from` is not an error
// (0 rows changed).
func (s *Store) RenameTask(userID int64, from, to string) (int64, error) {
	res, err := s.db.Exec(`UPDATE sessions SET task = ? WHERE user_id = ? AND task = ?`, to, userID, from)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetSessionTitle sets the title of a session owned by userID (empty is
// allowed — the UI falls back to "(无标题)"). Returns ErrNotFound when the
// session does not exist or belongs to another user.
func (s *Store) SetSessionTitle(id, userID int64, title string) error {
	res, err := s.db.Exec(`UPDATE sessions SET title = ? WHERE id = ? AND user_id = ?`, title, id, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// TaskEntry is one message of a task group's merged timeline, carrying the
// session (id, agent, title) it came from.
type TaskEntry struct {
	Message
	SessionID    int64
	Agent        string
	SessionTitle string
}

const (
	taskTranscriptDefaultLimit = 2000
	taskTranscriptMaxLimit     = 5000
)

// ListTaskTranscript returns a task group's sessions (started_at ascending,
// message counts filled — the timeline legend) and its merged transcript:
// the most recent `limit` messages across all member sessions by created_at,
// delivered oldest-first (newest-first from SQL, reversed in Go). limit
// defaults to 2000 and caps at 5000.
func (s *Store) ListTaskTranscript(userID int64, task string, limit int) ([]*Session, []*TaskEntry, error) {
	if limit <= 0 {
		limit = taskTranscriptDefaultLimit
	}
	if limit > taskTranscriptMaxLimit {
		limit = taskTranscriptMaxLimit
	}
	sessions, err := s.listTaskSessions(userID, task)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.Query(`
		SELECT m.session_id, s.agent, s.title, m.seq, m.external_message_id, m.role, m.content, m.tool_name, m.created_at
		FROM messages m JOIN sessions s ON s.id = m.session_id
		WHERE s.user_id = ? AND s.task = ?
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT ?`, userID, task, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("list task transcript: %w", err)
	}
	defer rows.Close()
	var entries []*TaskEntry
	for rows.Next() {
		var e TaskEntry
		var extID, tool sql.NullString
		if err := rows.Scan(&e.SessionID, &e.Agent, &e.SessionTitle, &e.Seq,
			&extID, &e.Role, &e.Content, &tool, &e.CreatedAt); err != nil {
			return nil, nil, err
		}
		if extID.Valid {
			v := extID.String
			e.ExternalMessageID = &v
		}
		if tool.Valid {
			v := tool.String
			e.ToolName = &v
		}
		entries = append(entries, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// SQL delivers newest-first; the timeline renders oldest-first.
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	return sessions, entries, nil
}

// listTaskSessions returns the sessions carrying a task label, oldest
// started first.
func (s *Store) listTaskSessions(userID int64, task string) ([]*Session, error) {
	rows, err := s.db.Query(`
		SELECT id, user_id, agent, external_session_id, title, cwd, repo_url, task, started_at, updated_at, is_final,
			(SELECT COUNT(*) FROM messages mc WHERE mc.session_id = sessions.id)
		FROM sessions
		WHERE user_id = ? AND task = ?
		ORDER BY started_at ASC, id ASC`, userID, task)
	if err != nil {
		return nil, fmt.Errorf("list task sessions: %w", err)
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		var v Session
		if err := rows.Scan(&v.ID, &v.UserID, &v.Agent, &v.ExternalSessionID, &v.Title, &v.Cwd,
			&v.RepoURL, &v.Task, &v.StartedAt, &v.UpdatedAt, &v.IsFinal, &v.MessageCount); err != nil {
			return nil, err
		}
		out = append(out, &v)
	}
	return out, rows.Err()
}

// DeleteSession removes a session owned by userID together with all its
// messages and git links (the FTS triggers keep the index in sync).
// Returns ErrNotFound when the session does not exist or belongs to
// another user.
func (s *Store) DeleteSession(id, userID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sid int64
	err = tx.QueryRow(`SELECT id FROM sessions WHERE id = ? AND user_id = ?`, id, userID).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := deleteSessionData(tx, sid); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteSessionData(q queryer, sessionID int64) error {
	for _, stmt := range []string{
		`DELETE FROM messages WHERE session_id = ?`,
		`DELETE FROM git_links WHERE session_id = ?`,
		`DELETE FROM sessions WHERE id = ?`,
	} {
		if _, err := q.Exec(stmt, sessionID); err != nil {
			return err
		}
	}
	return nil
}

// PruneSessions deletes the user's sessions whose updated_at is strictly
// older than before (RFC3339), cascading to messages and links, and returns
// how many sessions were removed.
func (s *Store) PruneSessions(userID int64, before string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM sessions WHERE user_id = ? AND updated_at < ?`, userID, before)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := deleteSessionData(tx, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// VacuumInto writes a consistent snapshot of the database to path (WAL-safe
// backup; unlike a raw file copy it cannot tear mid-checkpoint). The target
// must not exist yet.
func (s *Store) VacuumInto(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

// orderClause builds the ORDER BY for ListSessions from white-listed
// Sort/Order values; anything invalid falls back to updated_at desc.
func orderClause(f SessionFilter) string {
	col := "s.updated_at"
	if f.Sort == "started_at" {
		col = "s.started_at"
	}
	dir := "DESC"
	if f.Order == "asc" {
		dir = "ASC"
	}
	return `ORDER BY ` + col + ` ` + dir + `, s.id ` + dir
}

// Project aggregates the sessions belonging to one repo (see ListProjects).
type Project struct {
	RepoURL      string
	SessionCount int
	LastActivity string // max updated_at of the member sessions
}

// ListProjects returns the repo-grouped view of a user's sessions. A session
// belongs to a repo when either its repo_url main field or one of its
// git_links rows names that repo (both stored normalized, so they aggregate
// naturally); sessions are counted once per project. Sessions with an empty
// repo (in both places) are excluded. Projects order by last_activity desc.
func (s *Store) ListProjects(userID int64) ([]*Project, error) {
	rows, err := s.db.Query(`
		SELECT r.repo, COUNT(DISTINCT r.sid), MAX(r.updated_at)
		FROM (
			SELECT s.id AS sid, s.repo_url AS repo, s.updated_at AS updated_at
				FROM sessions s
				WHERE s.user_id = ? AND s.repo_url <> ''
			UNION
			SELECT s.id, gl.repo_url, s.updated_at
				FROM sessions s JOIN git_links gl ON gl.session_id = s.id
				WHERE s.user_id = ? AND gl.repo_url <> ''
		) r
		GROUP BY r.repo
		ORDER BY MAX(r.updated_at) DESC`,
		userID, userID)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	var out []*Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.RepoURL, &p.SessionCount, &p.LastActivity); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}
