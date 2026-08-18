// Package store provides SQLite persistence for sessions, messages,
// git links, users and API tokens.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"recordaisys/internal/gitlink"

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

// Ping verifies database connectivity with a trivial query.
func (s *Store) Ping() error {
	return s.db.Ping()
}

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

// schemaVersion is the current schema revision. Bump it when adding a
// migration below.
const schemaVersion = 4

// migrations holds the incremental DDL moving a database from version n-1
// to n. Version 1 is the baseline created by schemaStatements above and is
// also what a pre-versioning database is assumed to be at (its tables match
// the baseline; CREATE IF NOT EXISTS re-runs are no-ops).
var migrations = map[int][]string{
	2: {
		`ALTER TABLE sessions ADD COLUMN task TEXT NOT NULL DEFAULT ''`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_user_task ON sessions(user_id, task)`,
	},
	3: {
		`ALTER TABLE api_tokens ADD COLUMN read_only INTEGER NOT NULL DEFAULT 0`,
	},
}

// goMigrations holds per-version Go migrations for changes SQL statements
// cannot express. Each runs after its version's DDL (if any) and before
// schema_version is recorded, so a failure retries on the next Open.
var goMigrations = map[int]func(*sql.DB) error{
	4: migrateV4NormalizeRepoURLs,
}

func (s *Store) migrate() error {
	for _, stmt := range schemaStatements {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// A database with no recorded version is at the baseline (version 1):
	// either freshly created above or a pre-versioning legacy database.
	current := 1
	if v, err := s.GetMeta("schema_version"); err != nil {
		return fmt.Errorf("migrate: read schema_version: %w", err)
	} else if v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return fmt.Errorf("migrate: invalid schema_version %q", v)
		}
		current = n
	}
	if current > schemaVersion {
		return fmt.Errorf("migrate: database schema version %d is newer than this binary (%d)", current, schemaVersion)
	}
	for v := current + 1; v <= schemaVersion; v++ {
		for _, stmt := range migrations[v] {
			if _, err := s.db.Exec(stmt); err != nil {
				return fmt.Errorf("migrate to v%d: %w", v, err)
			}
		}
		if fn := goMigrations[v]; fn != nil {
			if err := fn(s.db); err != nil {
				return fmt.Errorf("migrate to v%d: %w", v, err)
			}
		}
		if err := s.SetMeta("schema_version", strconv.Itoa(v)); err != nil {
			return fmt.Errorf("migrate: record schema_version %d: %w", v, err)
		}
	}
	return nil
}

// migrateV4NormalizeRepoURLs backfills repo URL normalization over rows
// written by pre-normalization binaries: sessions.repo_url and
// git_links.repo_url are rewritten to their canonical form (see
// gitlink.NormalizeRepoURL) so project grouping and repo filters agree.
// In git_links, differently spelled duplicates can fold onto the same
// UNIQUE(session_id, repo_url, commit_hash) key: UPDATE OR IGNORE keeps
// the existing row and the leftover still-raw duplicate is deleted — the
// same first-wins semantics as insert-time ON CONFLICT DO NOTHING. The
// migration is idempotent: already-normalized rows no longer change.
func migrateV4NormalizeRepoURLs(db *sql.DB) error {
	if err := normalizeSessionsRepoURLs(db); err != nil {
		return err
	}
	return normalizeGitLinksRepoURLs(db)
}

func normalizeSessionsRepoURLs(db *sql.DB) error {
	// Drain and close the cursor first: the single connection must be free
	// before the UPDATEs run.
	rows, err := db.Query(`SELECT id, repo_url FROM sessions WHERE repo_url <> '' ORDER BY id`)
	if err != nil {
		return err
	}
	type idRepo struct {
		id   int64
		repo string
	}
	var dirty []idRepo
	for rows.Next() {
		var r idRepo
		if err := rows.Scan(&r.id, &r.repo); err != nil {
			rows.Close()
			return err
		}
		if n := gitlink.NormalizeRepoURL(r.repo); n != r.repo {
			dirty = append(dirty, idRepo{r.id, n})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range dirty {
		if _, err := db.Exec(`UPDATE sessions SET repo_url = ? WHERE id = ?`, r.repo, r.id); err != nil {
			return err
		}
	}
	return nil
}

func normalizeGitLinksRepoURLs(db *sql.DB) error {
	rows, err := db.Query(`SELECT id, repo_url FROM git_links WHERE repo_url <> '' ORDER BY id`)
	if err != nil {
		return err
	}
	type idRepo struct {
		id   int64
		repo string // raw spelling, for detecting ignored updates
		norm string
	}
	var dirty []idRepo
	for rows.Next() {
		var r idRepo
		if err := rows.Scan(&r.id, &r.repo); err != nil {
			rows.Close()
			return err
		}
		if n := gitlink.NormalizeRepoURL(r.repo); n != r.repo {
			r.norm = n
			dirty = append(dirty, r)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range dirty {
		if _, err := db.Exec(`UPDATE OR IGNORE git_links SET repo_url = ? WHERE id = ?`, r.norm, r.id); err != nil {
			return err
		}
		// A still-raw row hit the natural key: a differently spelled
		// duplicate of an already-stored link. Drop it, first row wins.
		var cur string
		if err := db.QueryRow(`SELECT repo_url FROM git_links WHERE id = ?`, r.id).Scan(&cur); err != nil {
			return err
		}
		if cur != r.norm {
			if _, err := db.Exec(`DELETE FROM git_links WHERE id = ?`, r.id); err != nil {
				return err
			}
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
