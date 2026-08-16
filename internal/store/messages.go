package store

import (
	"context"
	"database/sql"
	"fmt"
)

// queryer is the subset of *sql.DB/*sql.Tx used by shared helpers.
type queryer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
	Prepare(query string) (*sql.Stmt, error)
}

// Message is one verbatim transcript entry.
type Message struct {
	Seq               int64
	ExternalMessageID *string
	Role              string
	Content           string
	ToolName          *string
	CreatedAt         string
}

// InsertMessages inserts messages keyed by (session_id, seq); duplicates are
// silently skipped. Returns how many rows were newly inserted.
func (s *Store) InsertMessages(sessionID int64, msgs []Message) (int, error) {
	return insertMessages(s.db, sessionID, msgs)
}

func insertMessages(q queryer, sessionID int64, msgs []Message) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	now := nowRFC3339()
	stmt, err := q.Prepare(`INSERT INTO messages(session_id, seq, external_message_id, role, content, tool_name, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, seq) DO NOTHING`)
	if err != nil {
		return 0, fmt.Errorf("prepare message insert: %w", err)
	}
	defer stmt.Close()
	inserted := 0
	for _, m := range msgs {
		res, err := stmt.Exec(sessionID, m.Seq, nullStr(m.ExternalMessageID), m.Role, m.Content,
			nullStr(m.ToolName), normTime(m.CreatedAt, now))
		if err != nil {
			return inserted, fmt.Errorf("insert message seq=%d: %w", m.Seq, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return inserted, err
		}
		inserted += int(n)
	}
	return inserted, nil
}

// ListMessages returns all messages of a session ordered by seq.
func (s *Store) ListMessages(sessionID int64) ([]*Message, error) {
	rows, err := s.db.Query(
		`SELECT seq, external_message_id, role, content, tool_name, created_at
		 FROM messages WHERE session_id = ? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

func scanMessages(rows *sql.Rows) ([]*Message, error) {
	var out []*Message
	for rows.Next() {
		var m Message
		var extID, tool sql.NullString
		if err := rows.Scan(&m.Seq, &extID, &m.Role, &m.Content, &tool, &m.CreatedAt); err != nil {
			return nil, err
		}
		if extID.Valid {
			v := extID.String
			m.ExternalMessageID = &v
		}
		if tool.Valid {
			v := tool.String
			m.ToolName = &v
		}
		out = append(out, &m)
	}
	return out, rows.Err()
}

// Ingest applies one incremental batch atomically: it upserts the session,
// inserts messages idempotently, and records auto git links. It returns the
// session id and the number of newly inserted messages.
func (s *Store) Ingest(ctx context.Context, in IngestInput) (sessionID int64, messagesInserted int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()

	sessionID, err = s.upsertSession(tx, in.Session)
	if err != nil {
		return 0, 0, err
	}

	messagesInserted, err = insertMessages(tx, sessionID, in.Messages)
	if err != nil {
		return 0, 0, err
	}

	now := nowRFC3339()
	for _, l := range in.Links {
		if l.RepoURL == "" || l.CommitHash == "" {
			continue
		}
		if _, err = tx.Exec(
			`INSERT INTO git_links(session_id, repo_url, commit_hash, note, created_by, created_at)
			 VALUES(?, ?, ?, NULL, 'auto', ?)
			 ON CONFLICT(session_id, repo_url, commit_hash) DO NOTHING`,
			sessionID, l.RepoURL, l.CommitHash, now); err != nil {
			return 0, 0, fmt.Errorf("insert git link: %w", err)
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, 0, err
	}
	return sessionID, messagesInserted, nil
}
