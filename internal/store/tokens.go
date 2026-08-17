package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// APIToken is an ingest/query credential. Only the SHA-256 hash is stored.
// A read-only token may query but never write (leak containment).
type APIToken struct {
	ID         int64
	UserID     int64
	Name       string
	TokenHash  string
	ReadOnly   bool
	CreatedAt  string
	LastUsedAt *string
}

// CreateAPIToken inserts a token record for userID.
func (s *Store) CreateAPIToken(userID int64, name, tokenHash string) (*APIToken, error) {
	return s.CreateAPITokenFlag(userID, name, tokenHash, false)
}

// CreateAPITokenFlag inserts a token record with an explicit read-only flag.
func (s *Store) CreateAPITokenFlag(userID int64, name, tokenHash string, readOnly bool) (*APIToken, error) {
	now := nowRFC3339()
	res, err := s.db.Exec(
		`INSERT INTO api_tokens(user_id, name, token_hash, read_only, created_at) VALUES(?, ?, ?, ?, ?)`,
		userID, name, tokenHash, readOnly, now)
	if err != nil {
		return nil, fmt.Errorf("create token: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &APIToken{ID: id, UserID: userID, Name: name, TokenHash: tokenHash, ReadOnly: readOnly, CreatedAt: now}, nil
}

// GetAPITokenByHash returns the token whose hash matches, or ErrNotFound.
func (s *Store) GetAPITokenByHash(tokenHash string) (*APIToken, error) {
	row := s.db.QueryRow(
		`SELECT id, user_id, name, token_hash, read_only, created_at, last_used_at
		 FROM api_tokens WHERE token_hash = ?`, tokenHash)
	var t APIToken
	var last sql.NullString
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.ReadOnly, &t.CreatedAt, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if last.Valid {
		v := last.String
		t.LastUsedAt = &v
	}
	return &t, nil
}

// touchThreshold throttles last_used_at refreshes: at high ingest rates a
// per-request UPDATE is pure write amplification, so the timestamp moves at
// most once a minute. Concurrent requests may race the predicate, but the
// worst case is an extra (harmless, idempotent) update.
const touchThreshold = 60 * time.Second

// TouchAPIToken updates last_used_at only when it is older than the
// threshold (or unset); errors are surfaced as before.
func (s *Store) TouchAPIToken(id int64) error {
	now := time.Now().UTC()
	cutoff := now.Add(-touchThreshold).Format(time.RFC3339)
	_, err := s.db.Exec(
		`UPDATE api_tokens SET last_used_at = ? WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)`,
		now.Format(time.RFC3339), id, cutoff)
	return err
}

// ListAPITokens returns all tokens belonging to userID.
func (s *Store) ListAPITokens(userID int64) ([]*APIToken, error) {
	rows, err := s.db.Query(
		`SELECT id, user_id, name, token_hash, read_only, created_at, last_used_at
		 FROM api_tokens WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIToken
	for rows.Next() {
		var t APIToken
		var last sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.ReadOnly, &t.CreatedAt, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			v := last.String
			t.LastUsedAt = &v
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}

// DeleteAPIToken deletes a token owned by userID. Returns ErrNotFound when
// the token does not exist or belongs to another user.
func (s *Store) DeleteAPIToken(userID, id int64) error {
	res, err := s.db.Exec(`DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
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
