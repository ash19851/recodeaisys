package store

import (
	"context"
	"database/sql"
	"fmt"

	"recordaisys/internal/gitlink"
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

// IngestStats reports what one ingest batch did to the message table.
type IngestStats struct {
	Inserted   int // rows newly appended
	Updated    int // existing rows refreshed via external_message_id
	Conflicted int // seq conflicts with different content that could not be resolved
}

// InsertMessages applies the incremental message batch. Identity resolution:
//
//   - A message carrying an external_message_id first updates the existing
//     row with that id (same logical message whose content evolved, e.g. an
//     opencode tool part migrating from input to output), keeping its seq.
//   - New rows insert keyed by (session_id, seq); exact duplicates are
//     skipped, keeping replays idempotent.
//   - On a (session_id, seq) conflict with different content and no external
//     id, the content-hash fallback applies: the stored row is kept as is and
//     the drift is reported via Conflicted, so existing data is never
//     overwritten or deleted.
//   - On a seq conflict with different content where the external_message_id
//     row does not exist yet (positional seq drift, e.g. a previously empty
//     part materialized mid-session), the message is appended at the end of
//     the session instead of being dropped.
func (s *Store) InsertMessages(sessionID int64, msgs []Message) (IngestStats, error) {
	return insertMessages(s.db, sessionID, msgs)
}

func insertMessages(q queryer, sessionID int64, msgs []Message) (IngestStats, error) {
	var stats IngestStats
	if len(msgs) == 0 {
		return stats, nil
	}
	now := nowRFC3339()
	insertStmt, err := q.Prepare(`INSERT INTO messages(session_id, seq, external_message_id, role, content, tool_name, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, seq) DO NOTHING`)
	if err != nil {
		return stats, fmt.Errorf("prepare message insert: %w", err)
	}
	defer insertStmt.Close()
	// The UPDATE doubles as identity claim: matching by external_message_id
	// (even when content is identical) prevents a seq-shifted resend from
	// inserting a duplicate row under the new seq.
	updateStmt, err := q.Prepare(`UPDATE messages SET role = ?, content = ?, tool_name = ?
		WHERE session_id = ? AND external_message_id = ?`)
	if err != nil {
		return stats, fmt.Errorf("prepare message update: %w", err)
	}
	defer updateStmt.Close()

	maxSeq, knowMax := int64(0), false
	for _, m := range msgs {
		if m.ExternalMessageID != nil {
			res, err := updateStmt.Exec(m.Role, m.Content, nullStr(m.ToolName), sessionID, *m.ExternalMessageID)
			if err != nil {
				return stats, fmt.Errorf("update message external_message_id=%s: %w", *m.ExternalMessageID, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return stats, err
			} else if n > 0 {
				stats.Updated++
				continue
			}
		}
		res, err := insertStmt.Exec(sessionID, m.Seq, nullStr(m.ExternalMessageID), m.Role, m.Content,
			nullStr(m.ToolName), normTime(m.CreatedAt, now))
		if err != nil {
			return stats, fmt.Errorf("insert message seq=%d: %w", m.Seq, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return stats, err
		}
		if n > 0 {
			stats.Inserted++
			if !knowMax || m.Seq > maxSeq {
				maxSeq, knowMax = m.Seq, true
			}
			continue
		}

		// (session_id, seq) is occupied: compare content (the exact form of
		// a content-hash check) to tell a true duplicate from a rewrite.
		var stored string
		if err := q.QueryRow(`SELECT content FROM messages WHERE session_id = ? AND seq = ?`,
			sessionID, m.Seq).Scan(&stored); err != nil {
			return stats, fmt.Errorf("load conflicting message seq=%d: %w", m.Seq, err)
		}
		if stored == m.Content {
			continue // duplicate replay, nothing to do
		}
		if m.ExternalMessageID == nil {
			// No external id to locate the intended row: keep the stored
			// row untouched and surface the drift instead of guessing.
			stats.Conflicted++
			continue
		}
		// The external_message_id row does not exist yet and the seq slot
		// holds a different message: append rather than drop the content.
		if !knowMax {
			if err := q.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE session_id = ?`,
				sessionID).Scan(&maxSeq); err != nil {
				return stats, fmt.Errorf("load max seq: %w", err)
			}
			knowMax = true
		}
		maxSeq++
		if _, err := insertStmt.Exec(sessionID, maxSeq, nullStr(m.ExternalMessageID), m.Role, m.Content,
			nullStr(m.ToolName), normTime(m.CreatedAt, now)); err != nil {
			return stats, fmt.Errorf("append message external_message_id=%s: %w", *m.ExternalMessageID, err)
		}
		stats.Inserted++
	}
	return stats, nil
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

// CountMessages returns how many messages a session has.
func (s *Store) CountMessages(sessionID int64) (int64, error) {
	var n int64
	err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_id = ?`, sessionID).Scan(&n)
	return n, err
}

// ListMessagesBefore pages a session's transcript backwards: it returns at
// most limit messages with seq < beforeSeq (no upper bound when beforeSeq
// is 0), newest-first window internally, delivered ascending by seq — the
// natural shape for "load earlier" UI over a growing transcript.
func (s *Store) ListMessagesBefore(sessionID, beforeSeq int64, limit int) ([]*Message, error) {
	rows, err := s.db.Query(
		`SELECT seq, external_message_id, role, content, tool_name, created_at
		 FROM messages WHERE session_id = ? AND (? = 0 OR seq < ?)
		 ORDER BY seq DESC LIMIT ?`, sessionID, beforeSeq, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	msgs, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, nil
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
// session id and per-batch message statistics.
func (s *Store) Ingest(ctx context.Context, in IngestInput) (sessionID int64, stats IngestStats, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, stats, err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()

	sessionID, err = s.upsertSession(tx, in.Session)
	if err != nil {
		return 0, stats, err
	}

	stats, err = insertMessages(tx, sessionID, in.Messages)
	if err != nil {
		return 0, stats, err
	}

	now := nowRFC3339()
	for _, l := range in.Links {
		// CommitHash may be empty: a commit-less link marks logical-project
		// membership (marker-file association), like a manual project-only
		// link but with created_by 'auto'.
		if l.RepoURL == "" {
			continue
		}
		if _, err = tx.Exec(
			`INSERT INTO git_links(session_id, repo_url, commit_hash, note, created_by, created_at)
			 VALUES(?, ?, ?, NULL, 'auto', ?)
			 ON CONFLICT(session_id, repo_url, commit_hash) DO NOTHING`,
			sessionID, gitlink.NormalizeRepoURL(l.RepoURL), l.CommitHash, now); err != nil {
			return 0, stats, fmt.Errorf("insert git link: %w", err)
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, stats, err
	}
	return sessionID, stats, nil
}
