// Package config loads and saves the CLI configuration (~/.recall/config.toml)
// and the incremental upload state (~/.recall/state.json).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Dir returns the recall CLI home directory ($RECALL_HOME or ~/.recall).
func Dir() string {
	if d := os.Getenv("RECALL_HOME"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".recall"
	}
	return filepath.Join(home, ".recall")
}

// TmpDir is the scratch dir used to stage hook transcripts that would
// otherwise be deleted before the background upload reads them.
func TmpDir() string { return filepath.Join(Dir(), "tmp") }

// FileConfig returns the absolute path of config.toml.
func FileConfig() string { return filepath.Join(Dir(), "config.toml") }

// Config holds the server connection settings.
type Config struct {
	Server string
	Token  string
}

// LoadConfig reads config.toml. A missing file yields an empty config, not an
// error; commands that need a server check Server themselves.
func LoadConfig() (*Config, error) {
	b, err := os.ReadFile(filepath.Join(Dir(), "config.toml"))
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	c := &Config{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)
		switch key {
		case "server", "url":
			c.Server = value
		case "token":
			c.Token = value
		}
	}
	return c, nil
}

// SaveConfig writes config.toml, creating the directory if needed.
func SaveConfig(c *Config) error {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "server = %q\n", c.Server)
	fmt.Fprintf(&b, "token = %q\n", c.Token)
	return os.WriteFile(filepath.Join(Dir(), "config.toml"), []byte(b.String()), 0o600)
}

// SessionState is the per-(agent, external_session_id) upload progress.
type SessionState struct {
	Cursor    int64  `json:"cursor,omitempty"` // last line number already uploaded
	Head      string `json:"head,omitempty"`   // last reported HEAD commit
	Task      string `json:"task,omitempty"`   // task label this session is tagged with
	FinalSent bool   `json:"final_sent,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"` // RFC3339 of last successful upload
	LastError string `json:"last_error,omitempty"` // last failed collect; cleared on the next success
}

// State is the persisted set of session upload cursors.
type State struct {
	path     string
	Sessions map[string]*SessionState `json:"sessions"`
}

// LoadState reads state.json, returning an empty state when absent.
func LoadState() (*State, error) {
	path := filepath.Join(Dir(), "state.json")
	s := &State{path: path, Sessions: map[string]*SessionState{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.Sessions == nil {
		s.Sessions = map[string]*SessionState{}
	}
	s.path = path
	return s, nil
}

// Get returns the state of one session key (zero value when unknown).
func (s *State) Get(key string) SessionState {
	if v, ok := s.Sessions[key]; ok && v != nil {
		return *v
	}
	return SessionState{}
}

// Set stores the state of one session key.
func (s *State) Set(key string, v SessionState) {
	s.Sessions[key] = &v
}

// Save writes state.json atomically via a temp file rename.
func (s *State) Save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// SessionKey builds the state key for an agent session.
func SessionKey(agent, externalSessionID string) string {
	return agent + "/" + externalSessionID
}
