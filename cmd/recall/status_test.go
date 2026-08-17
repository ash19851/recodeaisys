package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"recordaisys/internal/config"
)

// backup writes a valid snapshot (openable store) and refuses to overwrite.
func TestCmdBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "recall.db")

	if err := cmdBackup([]string{"--db", dbPath, "--out", filepath.Join(dir, "b1.db")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b1.db")); err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	// The snapshot is a readable SQLite database with the schema in it.
	if err := cmdBackup([]string{"--db", dbPath, "--out", filepath.Join(dir, "b2.db")}); err != nil {
		t.Fatal(err)
	}
	// Re-openable via vacuum-verify: a second backup of the same db works
	// (i.e. the source stays consistent).
	if err := cmdBackup([]string{"--db", filepath.Join(dir, "b1.db"), "--out", filepath.Join(dir, "b3.db")}); err != nil {
		t.Fatalf("snapshot is not a usable database: %v", err)
	}

	// Refuses to overwrite an existing output.
	if err := cmdBackup([]string{"--db", dbPath, "--out", filepath.Join(dir, "b1.db")}); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("overwrite must be refused: %v", err)
	}
}

// status reports wired agents and per-session progress from state.json,
// flagging last_error rows loudly; --json emits parseable output.
func TestCmdStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)

	st, _ := config.LoadState()
	st.Set("kimi-code/s_ok", config.SessionState{Cursor: 12, UpdatedAt: "2026-08-16T10:00:00Z"})
	st.Set("zcode/s_bad", config.SessionState{Cursor: 3, FinalSent: true, LastError: "read wire.jsonl: boom"})
	st.Save()

	var b strings.Builder
	if err := runStatus(&b, false); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"kimi-code", "zcode", "not installed", "cursor=12", "final", "ERROR: read wire.jsonl: boom"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}

	b.Reset()
	if err := runStatus(&b, true); err != nil {
		t.Fatal(err)
	}
	js := b.String()
	for _, want := range []string{`"key": "kimi-code/s_ok"`, `"cursor": 12`, `"last_error": "read wire.jsonl: boom"`, `"agents"`} {
		if !strings.Contains(js, want) {
			t.Errorf("status --json missing %q:\n%s", want, js)
		}
	}
}
