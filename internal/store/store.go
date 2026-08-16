// Package store provides SQLite persistence for sessions, messages,
// git links, users and API tokens.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Sentinel errors returned by Store methods.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

// Store wraps a SQLite database holding all persisted state.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the database at path and runs migrations.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	// A single connection serializes writers and avoids SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS meta (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS users (
		id             INTEGER PRIMARY KEY,
		username       TEXT NOT NULL UNIQUE,
		password_bcrypt TEXT NOT NULL,
		is_admin       INTEGER NOT NULL DEFAULT 0,
		created_at     TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS api_tokens (
		id            INTEGER PRIMARY KEY,
		user_id       INTEGER NOT NULL REFERENCES users(id),
		name          TEXT NOT NULL,
		token_hash    TEXT NOT NULL UNIQUE,
		created_at    TEXT NOT NULL,
		last_used_at  TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS sessions (
		id                   INTEGER PRIMARY KEY,
		user_id              INTEGER NOT NULL REFERENCES users(id),
		agent                TEXT NOT NULL,
		external_session_id TEXT NOT NULL,
		title                TEXT NOT NULL DEFAULT '',
		cwd                  TEXT NOT NULL DEFAULT '',
		repo_url             TEXT NOT NULL DEFAULT '',
		started_at           TEXT NOT NULL DEFAULT '',
		updated_at           TEXT NOT NULL DEFAULT '',
		is_final             INTEGER NOT NULL DEFAULT 0,
		UNIQUE(user_id, agent, external_session_id)
	)`,
	`CREATE TABLE IF NOT EXISTS messages (
		id                   INTEGER PRIMARY KEY,
		session_id           INTEGER NOT NULL REFERENCES sessions(id),
		seq                  INTEGER NOT NULL,
		external_message_id  TEXT,
		role                 TEXT NOT NULL,
		content              TEXT NOT NULL,
		tool_name            TEXT,
		created_at           TEXT NOT NULL,
		UNIQUE(session_id, seq)
	)`,
	`CREATE TABLE IF NOT EXISTS git_links (
		id          INTEGER PRIMARY KEY,
		session_id  INTEGER NOT NULL REFERENCES sessions(id),
		repo_url    TEXT NOT NULL,
		commit_hash TEXT NOT NULL,
		note        TEXT,
		created_by  TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		UNIQUE(session_id, repo_url, commit_hash)
	)`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
		content,
		content='messages',
		content_rowid='id',
		tokenize='trigram'
	)`,
	`CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
		INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
	END`,
	`CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
		INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, old.content);
	END`,
	`CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE ON messages BEGIN
		INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, old.content);
		INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
	END`,
	`CREATE INDEX IF NOT EXISTS idx_sessions_user_updated ON sessions(user_id, updated_at)`,
	`CREATE INDEX IF NOT EXISTS idx_sessions_user_repo ON sessions(user_id, repo_url)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id)`,
	`CREATE INDEX IF NOT EXISTS idx_git_links_session ON git_links(session_id)`,
	`CREATE INDEX IF NOT EXISTS idx_git_links_commit ON git_links(commit_hash)`,
}

func (s *Store) migrate() error {
	for _, stmt := range schemaStatements {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	return nil
}

// GetMeta returns the value stored under key, or "" if absent.
func (s *Store) GetMeta(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return v, nil
}

// SetMeta stores value under key, overwriting any previous value.
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO meta(key, value) VALUES(?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// normTimeOpt normalizes an RFC3339 timestamp to UTC, keeping "" as "".
func normTimeOpt(v string) string {
	if v == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return v
}

// normTime is normTimeOpt with a default for empty values.
func normTime(v string, def string) string {
	if n := normTimeOpt(v); n != "" {
		return n
	}
	return def
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func nullStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// escapeLike escapes LIKE wildcards so s matches literally.
func escapeLike(s string) string {
	r := strings.ReplaceAll(s, `\`, `\\`)
	r = strings.ReplaceAll(r, `%`, `\%`)
	r = strings.ReplaceAll(r, `_`, `\_`)
	return r
}

// ftsPhrase turns a raw user query into a quoted FTS5 phrase.
func ftsPhrase(q string) string {
	return `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
}
