package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"recordaisys/internal/agents"
	"recordaisys/internal/collect"
	"recordaisys/internal/config"
	"recordaisys/internal/store"
)

// ---- recall prune / backup (retention, item 15) ----

// cmdPrune deletes the caller's sessions not updated since --before via
// POST /api/v1/prune.
func cmdPrune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	before := fs.String("before", "", "delete sessions last updated before this time (RFC3339)")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if *before == "" {
		return fmt.Errorf("usage: recall prune --before DATE (RFC3339, e.g. 2026-01-01T00:00:00Z)")
	}
	t, err := time.Parse(time.RFC3339, *before)
	if err != nil {
		return fmt.Errorf("--before must be RFC3339: %w", err)
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"before": t.UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	resp, err := cl.Prune(context.Background(), body)
	if err != nil {
		return err
	}
	os.Stdout.Write(resp)
	return nil
}

// cmdBackup writes a WAL-safe consistent snapshot of the database via
// VACUUM INTO (server-local, direct-DB mode like "user add" — run it on the
// machine holding the db file, ideally outside busy hours).
func cmdBackup(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dbPath := fs.String("db", "recall.db", "SQLite database path")
	out := fs.String("out", "", "output snapshot path (must not exist yet)")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if *out == "" {
		*out = "recall-backup-" + time.Now().UTC().Format("20060102-150405") + ".db"
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("output %s already exists (VACUUM INTO refuses to overwrite)", *out)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.VacuumInto(*out); err != nil {
		os.Remove(*out)
		return fmt.Errorf("backup: %w", err)
	}
	fi, _ := os.Stat(*out)
	fmt.Printf("backup written: %s (%d bytes)\n", *out, fi.Size())
	return nil
}

// ---- recall status (item 31) ----

// statusSession is one row of "recall status" output.
type statusSession struct {
	Key         string `json:"key"`
	Agent       string `json:"agent"`
	SessionID   string `json:"session_id"`
	Cursor      int64  `json:"cursor"`
	LocalLines  int64  `json:"local_lines,omitempty"` // kimi-code only; -1 = file gone
	FinalSent   bool   `json:"final_sent,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

// cmdStatus is the local "what is this machine recording" overview: wired
// agents plus per-session upload progress from state.json. Purely local —
// no server round-trip.
func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	return runStatus(os.Stdout, *asJSON)
}

func runStatus(w io.Writer, asJSON bool) error {
	agentStates := map[string]string{}
	for _, a := range []struct {
		name              string
		detect, integrated func() bool
	}{
		{"kimi-code", agents.DetectKimi, agents.KimiIntegrated},
		{"zcode", agents.DetectZcode, agents.ZcodeIntegrated},
		{"opencode", agents.DetectOpencode, func() bool { p, _ := agents.OpencodePluginState(); return p }},
	} {
		switch {
		case a.detect() && a.integrated():
			agentStates[a.name] = "wired"
		case a.detect():
			agentStates[a.name] = "installed (not wired, run recall install)"
		default:
			agentStates[a.name] = "not installed"
		}
	}

	state, err := config.LoadState()
	sessions := []statusSession{}
	if err == nil {
		for key, st := range state.Sessions {
			if st == nil {
				continue
			}
			agent, sid, _ := splitStateKey(key)
			row := statusSession{
				Key: key, Agent: agent, SessionID: sid,
				Cursor: st.Cursor, FinalSent: st.FinalSent,
				UpdatedAt: st.UpdatedAt, LastError: st.LastError,
			}
			if agent == "kimi-code" {
				row.LocalLines = -1
				if files, err := collect.FindKimiSessionFiles(kimiSessionsRoot(), sid); err == nil {
					row.LocalLines = int64(countTranscriptLines(files))
				}
			}
			sessions = append(sessions, row)
		}
		sort.Slice(sessions, func(i, j int) bool { return sessions[i].Key < sessions[j].Key })
	}

	if asJSON {
		out, err := json.MarshalIndent(map[string]any{
			"agents": agentStates, "sessions": sessions,
		}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(w, string(out))
		return nil
	}

	fmt.Fprintln(w, "agents:")
	for _, name := range []string{"kimi-code", "zcode", "opencode"} {
		fmt.Fprintf(w, "  %-10s %s\n", name+":", agentStates[name])
	}
	fmt.Fprintf(w, "sessions: %d\n", len(sessions))
	for _, s := range sessions {
		line := fmt.Sprintf("  %-40s cursor=%-6d", s.Key, s.Cursor)
		if s.LocalLines > 0 {
			line += fmt.Sprintf(" local=%-6d", s.LocalLines)
		} else if s.LocalLines < 0 {
			line += fmt.Sprintf(" %-13s", "local=gone")
		}
		if s.FinalSent {
			line += " final"
		}
		if s.UpdatedAt != "" {
			line += " last=" + shortTime(s.UpdatedAt)
		}
		fmt.Fprintln(w, line)
		if s.LastError != "" {
			fmt.Fprintf(w, "    ERROR: %s\n", s.LastError)
		}
	}
	return nil
}
