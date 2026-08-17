package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// User is an account able to log in or hold API tokens.
type User struct {
	ID             int64
	Username       string
	PasswordBcrypt string
	IsAdmin        bool
	CreatedAt      string
}

// CreateUser inserts a new user. Returns ErrConflict if the username is taken.
// Uniqueness is detected via the upsert's RowsAffected (0 = conflict), not by
// matching driver error strings, so driver upgrades cannot break it.
func (s *Store) CreateUser(username, passwordBcrypt string, isAdmin bool) (*User, error) {
	now := nowRFC3339()
	res, err := s.db.Exec(
		`INSERT INTO users(username, password_bcrypt, is_admin, created_at)
		 VALUES(?, ?, ?, ?)
		 ON CONFLICT(username) DO NOTHING`,
		username, passwordBcrypt, isAdmin, now)
	if err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrConflict
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &User{ID: id, Username: username, PasswordBcrypt: passwordBcrypt, IsAdmin: isAdmin, CreatedAt: now}, nil
}

// GetUserByUsername returns the user with the given username or ErrNotFound.
func (s *Store) GetUserByUsername(username string) (*User, error) {
	return scanUser(s.db.QueryRow(
		`SELECT id, username, password_bcrypt, is_admin, created_at FROM users WHERE username = ?`, username))
}

// GetUserByID returns the user with the given id or ErrNotFound.
func (s *Store) GetUserByID(id int64) (*User, error) {
	return scanUser(s.db.QueryRow(
		`SELECT id, username, password_bcrypt, is_admin, created_at FROM users WHERE id = ?`, id))
}

// ListUsers returns all users ordered by id.
func (s *Store) ListUsers() ([]*User, error) {
	rows, err := s.db.Query(
		`SELECT id, username, password_bcrypt, is_admin, created_at FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.PasswordBcrypt, &u.IsAdmin, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &u)
	}
	return out, rows.Err()
}

func scanUser(row *sql.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordBcrypt, &u.IsAdmin, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}
