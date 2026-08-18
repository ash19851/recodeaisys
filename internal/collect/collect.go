// Package collect parses local agent transcripts (JSONL event streams) into
// message sequences and uploads incremental batches to the server.
package collect

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"recordaisys/internal/gitlink"
)

// Message is one transcript entry ready for ingest.
type Message struct {
	Seq               int64   `json:"seq"`
	ExternalMessageID *string `json:"external_message_id"`
	Role              string  `json:"role"`
	Content           string  `json:"content"`
	ToolName          *string `json:"tool_name"`
	CreatedAt         string  `json:"created_at"`
}

// Commit is one new_commits entry of an ingest payload.
type Commit struct {
	RepoURL    string `json:"repo_url"`
	CommitHash string `json:"commit_hash"`
}

// Payload is the ingest request document. It is also used to inspect stdin
// JSON in "recall ingest".
type Payload struct {
	Agent             string    `json:"agent"`
	ExternalSessionID string    `json:"external_session_id"`
	Title             string    `json:"title,omitempty"`
	Cwd               string    `json:"cwd,omitempty"`
	Task              string    `json:"task,omitempty"`
	StartedAt         string    `json:"started_at,omitempty"`
	Final             bool      `json:"final,omitempty"`
	RepoURL           string    `json:"repo_url,omitempty"`
	HeadCommit        string    `json:"head_commit,omitempty"`
	// Project is the value of a .recall.toml marker found above Cwd, in
	// normalized repo form. It lets sessions associate with a logical project
	// when git detection yields nothing (non-git dirs) or when the project
	// spans several repos. The server treats it as repo fallback plus a
	// commit-less git_links membership row.
	Project    string    `json:"project,omitempty"`
	NewCommits []Commit  `json:"new_commits,omitempty"`
	Messages   []Message `json:"messages,omitempty"`
}

// Deps are the external effects of Run, injectable for tests.
type Deps struct {
	Git    func(cwd, lastHead string) gitlink.Result
	Upload func(ctx context.Context, body []byte) error
}

// Result reports what Run did.
type Result struct {
	Uploaded bool
	Messages int
	Cursor   int64
	Head     string
}

const titleMaxRunes = 80

// Run uploads the incremental delta of the transcript files for one session:
// messages with seq > cursor, plus new git commits since lastHead. On success
// it returns the new cursor (total line count) and the detected HEAD.
func Run(ctx context.Context, d Deps, agent, sessionID string, files []string, cwd, task string, final bool, cursor int64, lastHead string) (*Result, error) {
	msgs, total, err := ReadMessages(files)
	if err != nil {
		return nil, err
	}
	var newMsgs []Message
	for _, m := range msgs {
		if m.Seq > cursor {
			newMsgs = append(newMsgs, m)
		}
	}

	g := gitlink.Result{}
	if d.Git != nil && cwd != "" {
		g = d.Git(cwd, lastHead)
		// Upload only the normalized form, whatever the detector returned.
		g.RepoURL = gitlink.NormalizeRepoURL(g.RepoURL)
	}

	if len(newMsgs) == 0 && len(g.NewCommits) == 0 && !final {
		return &Result{Uploaded: false, Cursor: cursor, Head: g.HeadCommit}, nil
	}

	p := Payload{
		Agent:             agent,
		ExternalSessionID: sessionID,
		Final:             final,
		Task:              task,
		Messages:          newMsgs,
	}
	if cwd != "" {
		p.Cwd = cwd
	}
	if len(msgs) > 0 {
		p.StartedAt = msgs[0].CreatedAt
		for _, m := range msgs {
			if m.Role == "user" && m.Content != "" {
				p.Title = truncateRunes(m.Content, titleMaxRunes)
				break
			}
		}
	}
	p.RepoURL = g.RepoURL
	p.HeadCommit = g.HeadCommit
	for _, c := range g.NewCommits {
		p.NewCommits = append(p.NewCommits, Commit{RepoURL: g.RepoURL, CommitHash: c})
	}
	// Project marker: fallback when git found nothing (non-git cwd), or an
	// additional logical-project membership when it names another repo.
	if marker := FindMarkerProject(cwd); marker != "" && marker != p.RepoURL {
		p.Project = marker
	}

	body, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if d.Upload == nil {
		return nil, errors.New("collect: no uploader configured")
	}
	if err := d.Upload(ctx, body); err != nil {
		return nil, err
	}
	return &Result{Uploaded: true, Messages: len(newMsgs), Cursor: total, Head: g.HeadCommit}, nil
}

// ReadMessages reads all files in order and assigns seq = 1-based global line
// number across the concatenated stream, so replays are idempotent. Lines
// that are not recognizable messages still consume their seq slot.
//
// Any read failure — an unreadable file, an IO error, or a line over the
// 16MB scanner cap (huge tool results) — aborts with an error. A silently
// truncated read would advance the cursor on a partial transcript and lose
// everything after the failing line, so callers must treat the whole run as
// failed.
func ReadMessages(files []string) ([]Message, int64, error) {
	var msgs []Message
	lineNo := int64(0)
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			return nil, 0, fmt.Errorf("read %s: %w", path, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			lineNo++
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			if m, ok := ParseLine([]byte(line)); ok {
				m.Seq = lineNo
				msgs = append(msgs, m)
			}
		}
		if err := sc.Err(); err != nil {
			f.Close()
			return nil, 0, fmt.Errorf("read %s: %w", path, err)
		}
		f.Close()
	}
	return msgs, lineNo, nil
}

var roleFromType = map[string]string{
	"user": "user", "user_message": "user", "human": "user",
	"assistant": "assistant", "assistant_message": "assistant", "agent": "assistant",
	"system": "system", "system_message": "system",
	"tool_call": "tool_call", "tool_use": "tool_call", "function_call": "tool_call",
	"tool_result": "tool_result", "tool_output": "tool_result", "function_result": "tool_result",
}

func validRole(r string) bool {
	switch r {
	case "user", "assistant", "system", "tool_call", "tool_result":
		return true
	}
	return false
}

// ParseLine interprets one JSONL event. It tolerates several shapes found in
// the wild: flat {"type","content"} events, role-tagged objects, and nested
// "message" envelopes with string or block-array content. It returns false
// for blank, invalid, or unrecognized lines.
func ParseLine(line []byte) (Message, bool) {
	var raw map[string]any
	if err := json.Unmarshal(line, &raw); err != nil || len(raw) == 0 {
		return Message{}, false
	}

	text, blockTool, hasToolUse, isToolResult := extractContent(contentValue(raw))

	var m Message
	// Role precedence: tool-shaped content blocks win over a declared role
	// (Claude-style transcripts deliver tool results as "user" messages).
	switch {
	case isToolResult:
		m.Role = "tool_result"
	case hasToolUse:
		m.Role = "tool_call"
	default:
		if r, ok := stringAt(raw, "role"); ok && validRole(r) {
			m.Role = r
		} else if t, ok := stringAt(raw, "type"); ok {
			m.Role = roleFromType[t]
		}
	}
	if !validRole(m.Role) || text == "" {
		return Message{}, false
	}
	m.Content = text

	if blockTool != "" {
		t := blockTool
		m.ToolName = &t
	} else if t, ok := firstString(raw, "tool_name", "tool", "name"); ok {
		m.ToolName = &t
	}
	if id, ok := firstString(raw, "id", "message_id", "external_message_id"); ok {
		m.ExternalMessageID = &id
	}
	m.CreatedAt = timestampAt(raw)
	return m, true
}

// contentValue returns the content field, falling back to a plain "text"
// field, from raw or its nested "message" object.
func contentValue(raw map[string]any) any {
	if v, ok := firstNonNil(raw, "content"); ok {
		return v
	}
	if v, ok := firstNonNil(raw, "text"); ok {
		return v
	}
	return nil
}

// firstNonNil returns the first key present in raw or its nested "message"
// object whose value is non-nil.
func firstNonNil(raw map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := lookup(raw, k); ok {
			return v, true
		}
	}
	return nil, false
}

func firstString(raw map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := lookup(raw, k); ok {
			if s, ok := v.(string); ok && s != "" {
				return s, true
			}
		}
	}
	return "", false
}

func stringAt(raw map[string]any, key string) (string, bool) {
	v, ok := lookup(raw, key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func lookup(raw map[string]any, key string) (any, bool) {
	if v, ok := raw[key]; ok && v != nil {
		return v, true
	}
	if msg, ok := raw["message"].(map[string]any); ok {
		if v, ok := msg[key]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

// extractContent flattens the content field. String content passes through;
// block arrays concatenate text blocks, render tool_use blocks as the JSON of
// their input (capturing the tool name), and mark tool_result blocks.
func extractContent(v any) (text, toolName string, hasToolUse, isToolResult bool) {
	switch c := v.(type) {
	case string:
		return c, "", false, false
	case []any:
		var parts []string
		for _, b := range c {
			blk, ok := b.(map[string]any)
			if !ok {
				continue
			}
			switch blk["type"] {
			case "tool_use":
				hasToolUse = true
				if toolName == "" {
					if n, _ := blk["name"].(string); n != "" {
						toolName = n
					}
				}
				if in, err := json.Marshal(blk["input"]); err == nil {
					parts = append(parts, string(in))
				}
			case "tool_result":
				isToolResult = true
				if s, _ := blk["content"].(string); s != "" {
					parts = append(parts, s)
				}
			default:
				if s, _ := blk["text"].(string); s != "" {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, "\n"), toolName, hasToolUse, isToolResult
	}
	return "", "", false, false
}

// timestampAt reads the event time as a string, or as unix seconds when
// numeric, normalized to RFC3339 UTC when possible.
func timestampAt(raw map[string]any) string {
	v, ok := firstNonNil(raw, "created_at", "timestamp", "ts")
	if !ok {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return time.Unix(int64(t), 0).UTC().Format(time.RFC3339)
	}
	return ""
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// FindKimiSessionFiles locates the wire.jsonl files of a kimi-code session.
// The spec pins the layout ~/.kimi-code/sessions/<workDirKey>/<id>/agents/*/wire.jsonl
// but does not define workDirKey, so the session id directory is searched
// anywhere under root. When several session directories share the id, the one
// with the most recently modified wire.jsonl wins.
func FindKimiSessionFiles(root, sessionID string) ([]string, error) {
	if sessionID == "" {
		return nil, errors.New("kimi-code: --session-id is required")
	}
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable subtrees
		}
		if d.IsDir() && d.Name() == sessionID {
			dirs = append(dirs, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("kimi-code: session %q not found under %s", sessionID, root)
	}
	sort.Slice(dirs, func(i, j int) bool {
		return newestWireMtime(dirs[i]) > newestWireMtime(dirs[j])
	})
	files, err := filepath.Glob(filepath.Join(dirs[0], "agents", "*", "wire.jsonl"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("kimi-code: no agents/*/wire.jsonl in %s", dirs[0])
	}
	sort.Strings(files)
	return files, nil
}

func newestWireMtime(dir string) int64 {
	files, err := filepath.Glob(filepath.Join(dir, "agents", "*", "wire.jsonl"))
	if err != nil || len(files) == 0 {
		return 0
	}
	var newest int64
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && fi.ModTime().UnixNano() > newest {
			newest = fi.ModTime().UnixNano()
		}
	}
	return newest
}
