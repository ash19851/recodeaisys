package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Session is one recorded agent conversation.
type Session struct {
	ID                int64
	UserID            int64
	Agent             string
	ExternalSessionID string
	Title             string
	Cwd               string
	RepoURL           string
	StartedAt         string
	UpdatedAt         string
	IsFinal           bool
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
	StartedAt         string
	Final             bool
}

// LinkInput is a repo/commit pair reported by ingest.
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
	now := nowRFC3339()
	started := normTimeOpt(u.StartedAt)
	var id int64
	err := q.QueryRow(`
		INSERT INTO sessions(user_id, agent, external_session_id, title, cwd, repo_url, started_at, updated_at, is_final)
		VALUES(?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), ?), ?, ?)
		ON CONFLICT(user_id, agent, external_session_id) DO UPDATE SET
			title      = COALESCE(NULLIF(excluded.title, ''), sessions.title),
			cwd        = COALESCE(NULLIF(excluded.cwd, ''), sessions.cwd),
			repo_url   = COALESCE(NULLIF(excluded.repo_url, ''), sessions.repo_url),
			started_at = CASE WHEN ? <> '' THEN excluded.started_at ELSE sessions.started_at END,
			updated_at = excluded.updated_at,
			is_final   = sessions.is_final OR excluded.is_final
		RETURNING id`,
		u.UserID, u.Agent, u.ExternalSessionID, u.Title, u.Cwd, u.RepoURL,
		started, now, now, u.Final, started).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert session: %w", err)
	}
	return id, nil
}

// GetSession returns a session owned by userID, or ErrNotFound.
func (s *Store) GetSession(id, userID int64) (*Session, error) {
	return scanSession(s.db.QueryRow(
		`SELECT id, user_id, agent, external_session_id, title, cwd, repo_url, started_at, updated_at, is_final
		 FROM sessions WHERE id = ? AND user_id = ?`, id, userID))
}

func scanSession(row *sql.Row) (*Session, error) {
	var v Session
	err := row.Scan(&v.ID, &v.UserID, &v.Agent, &v.ExternalSessionID, &v.Title, &v.Cwd,
		&v.RepoURL, &v.StartedAt, &v.UpdatedAt, &v.IsFinal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// SessionFilter narrows ListSessions. All fields optional except UserID.
// From/To bound started_at inclusively; results sort by updated_at desc.
type SessionFilter struct {
	UserID int64
	Repo   string // exact repo_url match
	Commit string // commit_hash prefix match
	Agent  string // exact agent match
	Query  string // FTS phrase over message content
	From   string // RFC3339, inclusive lower bound on started_at
	To     string // RFC3339, inclusive upper bound on started_at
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
		sb.WriteString(` AND s.repo_url = ?`)
		args = append(args, f.Repo)
	}
	if f.Agent != "" {
		sb.WriteString(` AND s.agent = ?`)
		args = append(args, f.Agent)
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
		sb.WriteString(` AND s.id IN (
			SELECT session_id FROM messages
			WHERE id IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?))`)
		args = append(args, ftsPhrase(f.Query))
	}

	var total int
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT s.id)`+sb.String(), args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count sessions: %w", err)
	}

	listSQL := `SELECT DISTINCT s.id, s.user_id, s.agent, s.external_session_id, s.title, s.cwd, s.repo_url, s.started_at, s.updated_at, s.is_final` +
		sb.String() + ` ORDER BY s.updated_at DESC, s.id DESC LIMIT ? OFFSET ?`
	rows, err := s.db.Query(listSQL, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		var v Session
		if err := rows.Scan(&v.ID, &v.UserID, &v.Agent, &v.ExternalSessionID, &v.Title, &v.Cwd,
			&v.RepoURL, &v.StartedAt, &v.UpdatedAt, &v.IsFinal); err != nil {
			return nil, 0, err
		}
		out = append(out, &v)
	}
	return out, total, rows.Err()
}
