package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"recordaisys/internal/collect"
	"recordaisys/internal/config"
	"recordaisys/internal/gitlink"
)
func cmdCollect(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: recall collect <agent> [--session-id S] [--cwd D] [--transcript-path P] [--hook-json] [--final]")
	}
	agent := args[0]
	fs := flag.NewFlagSet("collect "+agent, flag.ContinueOnError)
	sessionID := fs.String("session-id", "", "agent-native session id")
	cwd := fs.String("cwd", "", "working directory to associate git state from")
	transcriptPath := fs.String("transcript-path", "", "path to a transcript JSONL file (zcode)")
	task := fs.String("task", "", "task label to tag the session with (default: $RECALL_TASK_ID, then the value stored in state.json)")
	final := fs.Bool("final", false, "mark the session as final (SessionEnd/Stop hooks)")
	hookJSON := fs.Bool("hook-json", false, "read agent hook payload (session_id, cwd, transcript_path) from stdin")
	if err := parseReordered(fs, args[1:]); err != nil {
		return err
	}
	if *hookJSON {
		hp, err := readHookPayload(os.Stdin)
		if err != nil {
			return err
		}
		*sessionID, *cwd, *transcriptPath = mergeHook(*sessionID, *cwd, *transcriptPath, hp)
	}
	if *sessionID == "" {
		return fmt.Errorf("--session-id is required (directly or via --hook-json stdin)")
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	state, err := config.LoadState()
	if err != nil {
		return err
	}
	key := config.SessionKey(agent, *sessionID)
	st := state.Get(key)

	var files []string
	switch agent {
	case "kimi-code":
		files, err = collect.FindKimiSessionFiles(kimiSessionsRoot(), *sessionID)
		if err != nil {
			return err
		}
	case "zcode":
		if *transcriptPath == "" {
			return fmt.Errorf("zcode: --transcript-path is required")
		}
		if _, err := os.Stat(*transcriptPath); err != nil {
			return fmt.Errorf("zcode: transcript %s: %w", *transcriptPath, err)
		}
		files = []string{*transcriptPath}
	default:
		return fmt.Errorf("unsupported agent %q (kimi-code, zcode)", agent)
	}

	workDir := *cwd
	if workDir == "" {
		workDir, _ = os.Getwd()
	}

	// Task label priority: --task flag > RECALL_TASK_ID env > state.json.
	// The resolved value is persisted in state.json so later incremental
	// uploads keep the tag even after the env var goes away (no drift).
	taskLabel := firstNonEmpty(*task, os.Getenv("RECALL_TASK_ID"), st.Task)

	res, err := collect.Run(context.Background(), collect.Deps{
		Git:    gitlink.Detect,
		Upload: func(ctx context.Context, body []byte) error { _, err := cl.Ingest(ctx, body); return err },
	}, agent, *sessionID, files, workDir, taskLabel, *final && !st.FinalSent, st.Cursor, st.Head)
	if err != nil {
		// A failed run must not advance the cursor or delete staged zcode
		// transcripts; record the failure in state.json so it stays visible
		// until the next successful upload clears it.
		st.LastError = err.Error()
		state.Set(key, st)
		if saveErr := state.Save(); saveErr != nil {
			return fmt.Errorf("%w (also failed to save state: %v)", err, saveErr)
		}
		return err
	}

	newSt := config.SessionState{
		Cursor:    res.Cursor,
		Head:      firstNonEmpty(res.Head, st.Head),
		Task:      taskLabel,
		FinalSent: st.FinalSent || (*final && res.Uploaded),
	}
	if res.Uploaded {
		newSt.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	} else {
		newSt.UpdatedAt = st.UpdatedAt
	}
	state.Set(key, newSt)
	if err := state.Save(); err != nil {
		return fmt.Errorf("session uploaded but state not saved: %w", err)
	}
	cleanupStaged(files)

	if res.Uploaded {
		fmt.Printf("session %s: uploaded %d message(s), cursor=%d, head=%s\n",
			*sessionID, res.Messages, res.Cursor, orDash(newSt.Head))
	} else {
		fmt.Printf("session %s: up to date (cursor=%d)\n", *sessionID, res.Cursor)
	}
	return nil
}

func cmdIngest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	body, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return fmt.Errorf("ingest: empty stdin")
	}

	// Enrich empty fields (task env, git state detected from cwd, project
	// marker) so senders like the opencode plugin — which report cwd but
	// never run git detection themselves — still associate with the project.
	// Unparseable bodies are posted as-is, keeping the pipe transparent.
	var p collect.Payload
	if err := json.Unmarshal(body, &p); err == nil && p.Agent != "" && p.ExternalSessionID != "" {
		if state, err := config.LoadState(); err == nil {
			st := state.Get(config.SessionKey(p.Agent, p.ExternalSessionID))
			collect.EnrichPayload(&p, st.Head, gitlink.Detect)
			if enriched, err := json.Marshal(p); err == nil {
				body = enriched
			}
		}
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	resp, err := cl.Ingest(context.Background(), body)
	if err != nil {
		return err
	}
	os.Stdout.Write(resp)

	// Refresh the local cursor so later "collect" runs stay incremental.
	if p.Agent != "" && p.ExternalSessionID != "" {
		if err := advanceState(&p); err != nil {
			fmt.Fprintf(os.Stderr, "warning: state not updated: %v\n", err)
		}
	}
	return nil
}

func advanceState(p *collect.Payload) error {
	state, err := config.LoadState()
	if err != nil {
		return err
	}
	key := config.SessionKey(p.Agent, p.ExternalSessionID)
	st := state.Get(key)
	var max int64
	for _, m := range p.Messages {
		if m.Seq > max {
			max = m.Seq
		}
	}
	if max > st.Cursor {
		st.Cursor = max
	}
	if p.Task != "" {
		st.Task = p.Task // empty does not overwrite: no tag churn on untagged resends
	}
	if p.HeadCommit != "" {
		st.Head = p.HeadCommit
	}
	if p.Final {
		st.FinalSent = true
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	state.Set(key, st)
	return state.Save()
}

// kimiSessionsRoot returns the kimi-code sessions directory.
func kimiSessionsRoot() string {
	if d := os.Getenv("KIMI_CODE_HOME"); d != "" {
		return filepath.Join(d, "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".kimi-code/sessions"
	}
	return filepath.Join(home, ".kimi-code", "sessions")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---- agent hook plumbing ----

// hookPayload is the subset of agent hook stdin JSON that collect needs.
type hookPayload struct {
	SessionID      string `json:"session_id"`
	Cwd            string `json:"cwd"`
	TranscriptPath string `json:"transcript_path"`
}

func readHookPayload(r io.Reader) (hookPayload, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return hookPayload{}, fmt.Errorf("read hook stdin: %w", err)
	}
	var p hookPayload
	if err := json.Unmarshal(b, &p); err != nil {
		return hookPayload{}, fmt.Errorf("parse hook JSON: %w", err)
	}
	return p, nil
}

// mergeHook fills empty flag values from the hook payload; explicit flags win.
func mergeHook(sessionID, cwd, transcriptPath string, hp hookPayload) (string, string, string) {
	if sessionID == "" {
		sessionID = hp.SessionID
	}
	if cwd == "" {
		cwd = hp.Cwd
	}
	if transcriptPath == "" {
		transcriptPath = hp.TranscriptPath
	}
	return sessionID, cwd, transcriptPath
}

// cmdHookPrep implements "recall hook-prep": it reads an agent hook payload
// from stdin and, when it references a transcript file, copies that file
// into the recall tmp dir synchronously (hook transcripts are deleted once
// the hook returns) and prints the payload with transcript_path rewritten.
// On any problem it prints the input unchanged; it never fails the hook.
func cmdHookPrep(args []string) error {
	fs := flag.NewFlagSet("hook-prep", flag.ContinueOnError)
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	return hookPrep(os.Stdin, os.Stdout)
}

func hookPrep(in io.Reader, out io.Writer) error {
	b, err := io.ReadAll(in)
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	passthrough := func() { _, _ = out.Write(b) }

	var hp hookPayload
	if err := json.Unmarshal(b, &hp); err != nil || hp.TranscriptPath == "" {
		passthrough()
		return nil
	}
	src, err := os.Open(hp.TranscriptPath)
	if err != nil {
		passthrough()
		return nil
	}
	defer src.Close()

	if err := os.MkdirAll(config.TmpDir(), 0o700); err != nil {
		passthrough()
		return nil
	}
	gcStaged(config.TmpDir(), stagedRetention, time.Now())
	dst, err := os.CreateTemp(config.TmpDir(), filepath.Base(hp.TranscriptPath)+".*")
	if err != nil {
		passthrough()
		return nil
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(dst.Name())
		passthrough()
		return nil
	}
	if err := dst.Close(); err != nil {
		os.Remove(dst.Name())
		passthrough()
		return nil
	}

	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		os.Remove(dst.Name())
		passthrough()
		return nil
	}
	m["transcript_path"] = dst.Name()
	rewritten, err := json.Marshal(m)
	if err != nil {
		os.Remove(dst.Name())
		passthrough()
		return nil
	}
	_, _ = out.Write(append(rewritten, '\n'))
	return nil
}

// cleanupStaged removes files staged by hook-prep once they have been read,
// keeping the tmp dir from accumulating transcript copies.
func cleanupStaged(files []string) {
	dir := config.TmpDir()
	for _, f := range files {
		if strings.HasPrefix(f, dir+string(os.PathSeparator)) {
			_ = os.Remove(f)
		}
	}
}

// stagedRetention is how long hook-prep copies are kept before GC: uploads
// can fail for days (server down), and the staged copy is the only surviving
// transcript once the agent deletes its temp file.
const stagedRetention = 7 * 24 * time.Hour

// gcStaged deletes staged transcript copies whose mtime is older than keep.
// Best effort: it must never break the hook, so all errors are ignored.
func gcStaged(dir string, keep time.Duration, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-keep)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
