package store

import (
	"database/sql"
	"errors"
	"fmt"

	"recordaisys/internal/gitlink"
)

// GitLink associates a session with a repo commit.
type GitLink struct {
	ID         int64
	SessionID  int64
	RepoURL    string
	CommitHash string
	Note       *string
	CreatedBy  string
	CreatedAt  string
}

// AddGitLink inserts a link unless an identical (session, repo, commit)
// already exists. The repo URL is normalized before storing (see
// gitlink.NormalizeRepoURL), so differently-spelled duplicates fold onto one
// row. It returns the stored link and whether it was newly created.
func (s *Store) AddGitLink(sessionID int64, repoURL, commitHash string, note *string, createdBy string) (*GitLink, bool, error) {
	repoURL = gitlink.NormalizeRepoURL(repoURL)
	res, err := s.db.Exec(
		`INSERT INTO git_links(session_id, repo_url, commit_hash, note, created_by, created_at)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id, repo_url, commit_hash) DO NOTHING`,
		sessionID, repoURL, commitHash, nullStr(note), createdBy, nowRFC3339())
	if err != nil {
		return nil, false, fmt.Errorf("add git link: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	link, err := s.getGitLinkByNaturalKey(sessionID, repoURL, commitHash)
	if err != nil {
		return nil, false, err
	}
	return link, n > 0, nil
}

func (s *Store) getGitLinkByNaturalKey(sessionID int64, repoURL, commitHash string) (*GitLink, error) {
	return scanGitLink(s.db.QueryRow(
		`SELECT id, session_id, repo_url, commit_hash, note, created_by, created_at
		 FROM git_links WHERE session_id = ? AND repo_url = ? AND commit_hash = ?`,
		sessionID, repoURL, commitHash))
}

// DeleteGitLink deletes a link owned (via its session) by userID.
// Returns ErrNotFound when the link does not exist or belongs to another user.
func (s *Store) DeleteGitLink(id, userID int64) error {
	res, err := s.db.Exec(
		`DELETE FROM git_links WHERE id = ? AND session_id IN (SELECT id FROM sessions WHERE user_id = ?)`,
		id, userID)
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

// ListGitLinks returns all links of a session ordered by id.
func (s *Store) ListGitLinks(sessionID int64) ([]*GitLink, error) {
	rows, err := s.db.Query(
		`SELECT id, session_id, repo_url, commit_hash, note, created_by, created_at
		 FROM git_links WHERE session_id = ? ORDER BY id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*GitLink
	for rows.Next() {
		l, err := scanGitLinkRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func scanGitLink(row *sql.Row) (*GitLink, error) {
	var l GitLink
	var note sql.NullString
	err := row.Scan(&l.ID, &l.SessionID, &l.RepoURL, &l.CommitHash, &note, &l.CreatedBy, &l.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if note.Valid {
		v := note.String
		l.Note = &v
	}
	return &l, nil
}

func scanGitLinkRow(rows *sql.Rows) (*GitLink, error) {
	var l GitLink
	var note sql.NullString
	if err := rows.Scan(&l.ID, &l.SessionID, &l.RepoURL, &l.CommitHash, &note, &l.CreatedBy, &l.CreatedAt); err != nil {
		return nil, err
	}
	if note.Valid {
		v := note.String
		l.Note = &v
	}
	return &l, nil
}
