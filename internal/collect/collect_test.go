package collect

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"recordaisys/internal/gitlink"
)

const kimiFixture = "testdata/kimi-code/wire.jsonl"
const zcodeFixture = "testdata/zcode/transcript.jsonl"

func strPtr(v string) *string { return &v }

func TestParseKimiFixture(t *testing.T) {
	msgs, total, err := ReadMessages([]string{kimiFixture})
	if err != nil {
		t.Fatal(err)
	}
	if total != 6 {
		t.Fatalf("total lines = %d, want 6", total)
	}
	if len(msgs) != 5 {
		t.Fatalf("parsed %d messages, want 5 (session.start skipped)", len(msgs))
	}
	want := []struct {
		seq      int64
		role     string
		content  string
		toolName *string
		extID    *string
	}{
		{2, "user", "修复登录页面的 bug", nil, strPtr("msg_u1")},
		{3, "assistant", "我先看一下相关代码", nil, strPtr("msg_a1")},
		{4, "tool_call", `{"cmd":"grep login *.go"}`, strPtr("bash"), strPtr("msg_t1")},
		{5, "tool_result", "login.go:42: bug here", strPtr("bash"), strPtr("msg_r1")},
		{6, "assistant", "修好了，改动在 login.go", nil, strPtr("msg_a2")},
	}
	for i, w := range want {
		m := msgs[i]
		if m.Seq != w.seq || m.Role != w.role || m.Content != w.content {
			t.Errorf("msgs[%d] = seq %d role %s content %q, want %d/%s/%q", i, m.Seq, m.Role, m.Content, w.seq, w.role, w.content)
		}
		if (m.ToolName == nil) != (w.toolName == nil) || (w.toolName != nil && *m.ToolName != *w.toolName) {
			t.Errorf("msgs[%d].ToolName = %v, want %v", i, m.ToolName, w.toolName)
		}
		if (m.ExternalMessageID == nil) != (w.extID == nil) || (w.extID != nil && *m.ExternalMessageID != *w.extID) {
			t.Errorf("msgs[%d].ExternalMessageID = %v, want %v", i, m.ExternalMessageID, w.extID)
		}
	}
	if msgs[0].CreatedAt != "2026-01-01T08:00:00+08:00" {
		t.Errorf("msgs[0].CreatedAt = %q, want passthrough", msgs[0].CreatedAt)
	}
}

func TestParseZcodeFixture(t *testing.T) {
	msgs, total, err := ReadMessages([]string{zcodeFixture})
	if err != nil {
		t.Fatal(err)
	}
	if total != 6 || len(msgs) != 6 {
		t.Fatalf("total=%d msgs=%d, want 6/6", total, len(msgs))
	}
	checks := []struct {
		idx      int
		seq      int64
		role     string
		contains string
		tool     *string
	}{
		{0, 1, "system", "Session started", nil},
		{1, 2, "user", "帮我重构这个模块", nil},
		{2, 3, "assistant", "好的，先看结构", nil},
		{3, 4, "tool_call", `"file":"a.go"`, strPtr("Edit")},
		{4, 5, "tool_result", "edit ok", nil},
		{5, 6, "assistant", "重构完成", nil},
	}
	for _, c := range checks {
		m := msgs[c.idx]
		if m.Seq != c.seq || m.Role != c.role || !strings.Contains(m.Content, c.contains) {
			t.Errorf("msgs[%d] = seq %d role %s content %q, want %d/%s/contains %q", c.idx, m.Seq, m.Role, m.Content, c.seq, c.role, c.contains)
		}
		if (m.ToolName == nil) != (c.tool == nil) || (c.tool != nil && *m.ToolName != *c.tool) {
			t.Errorf("msgs[%d].ToolName = %v, want %v", c.idx, m.ToolName, c.tool)
		}
	}
}

func TestParseLineSkips(t *testing.T) {
	for _, line := range []string{
		``,
		`not json`,
		`{"type":"progress","pct":42}`,
		`{"type":"user","content":""}`,
		`[]`,
	} {
		if _, ok := ParseLine([]byte(line)); ok {
			t.Errorf("ParseLine(%q) accepted, want skipped", line)
		}
	}
	// Numeric unix timestamp is normalized.
	m, ok := ParseLine([]byte(`{"type":"system","content":"hi","ts":1767225600}`))
	if !ok || m.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("numeric ts: ok=%v CreatedAt=%q", ok, m.CreatedAt)
	}
}

func TestRunIncrementalAndIdempotent(t *testing.T) {
	var bodies [][]byte
	deps := Deps{
		Git: func(cwd, lastHead string) gitlink.Result {
			return gitlink.Result{RepoURL: "git@x:u/r.git", HeadCommit: "h2", NewCommits: []string{"c1", "h2"}}
		},
		Upload: func(ctx context.Context, body []byte) error {
			bodies = append(bodies, body)
			return nil
		},
	}

	// First run: everything is new.
	res, err := Run(context.Background(), deps, "kimi-code", "s1", []string{kimiFixture}, "/w", "", false, 0, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Uploaded || res.Messages != 5 || res.Cursor != 6 || res.Head != "h2" {
		t.Fatalf("first run: %+v", res)
	}
	var p Payload
	if err := json.Unmarshal(bodies[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Agent != "kimi-code" || p.ExternalSessionID != "s1" || p.Cwd != "/w" {
		t.Errorf("payload ids: %+v", p)
	}
	if p.Title != "修复登录页面的 bug" {
		t.Errorf("title = %q", p.Title)
	}
	if p.StartedAt != "2026-01-01T08:00:00+08:00" {
		t.Errorf("started_at = %q", p.StartedAt)
	}
	if p.RepoURL != "x/u/r" || p.HeadCommit != "h2" {
		t.Errorf("git fields: %+v", p)
	}
	if len(p.NewCommits) != 2 || p.NewCommits[0].CommitHash != "c1" || p.NewCommits[1].CommitHash != "h2" {
		t.Errorf("new_commits: %+v", p.NewCommits)
	}
	if len(p.Messages) != 5 || p.Messages[0].Seq != 2 {
		t.Errorf("messages: %d entries, first seq %d", len(p.Messages), firstSeq(p.Messages))
	}

	// Second run with the advanced cursor and no new commits: no upload.
	noGit := deps
	noGit.Git = func(cwd, lastHead string) gitlink.Result {
		return gitlink.Result{RepoURL: "git@x:u/r.git", HeadCommit: "h2"}
	}
	res, err = Run(context.Background(), noGit, "kimi-code", "s1", []string{kimiFixture}, "/w", "", false, 6, "h2")
	if err != nil {
		t.Fatal(err)
	}
	if res.Uploaded || len(bodies) != 1 {
		t.Fatalf("second run should skip upload: %+v bodies=%d", res, len(bodies))
	}

	// Final flag forces one last upload even with nothing new.
	res, err = Run(context.Background(), noGit, "kimi-code", "s1", []string{kimiFixture}, "/w", "", true, 6, "h2")
	if err != nil || !res.Uploaded || res.Messages != 0 {
		t.Fatalf("final run: %+v err=%v", res, err)
	}
	var fp Payload
	if err := json.Unmarshal(bodies[1], &fp); err != nil || !fp.Final || fp.Messages != nil || fp.NewCommits != nil {
		t.Errorf("final payload: %+v err=%v", fp, err)
	}
}

func TestRunAppendGrowsDelta(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "wire.jsonl")
	os.WriteFile(f, []byte("{\"type\":\"user\",\"content\":\"one\"}\n"), 0o644)

	var uploaded [][]Message
	deps := Deps{Upload: func(ctx context.Context, b []byte) error {
		var p Payload
		json.Unmarshal(b, &p)
		uploaded = append(uploaded, p.Messages)
		return nil
	}}
	Run(context.Background(), deps, "zcode", "z1", []string{f}, "", "", false, 0, "")
	os.WriteFile(f, []byte("{\"type\":\"user\",\"content\":\"one\"}\n{\"type\":\"assistant\",\"content\":\"two\"}\n"), 0o644)
	res, err := Run(context.Background(), deps, "zcode", "z1", []string{f}, "", "", false, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.Cursor != 2 {
		t.Fatalf("delta run: %+v", res)
	}
	if len(uploaded) != 2 || len(uploaded[1]) != 1 || uploaded[1][0].Seq != 2 || uploaded[1][0].Content != "two" {
		t.Fatalf("uploaded deltas wrong: %+v", uploaded)
	}
}

// A line over the scanner's 16MB cap (huge tool results, base64 dumps) must
// surface as an error, not a silently truncated transcript.
func TestReadMessagesOverlongLineFails(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "wire.jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"user","content":"`)
	b.WriteString(strings.Repeat("a", 17*1024*1024))
	b.WriteString(`"}` + "\n")
	b.WriteString(`{"type":"assistant","content":"tail"}` + "\n")
	if err := os.WriteFile(f, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	msgs, total, err := ReadMessages([]string{f})
	if err == nil {
		t.Fatalf("overlong line must fail, got msgs=%d total=%d", len(msgs), total)
	}
	if !strings.Contains(err.Error(), f) {
		t.Errorf("error should name the file: %v", err)
	}
}

// IO errors while reading (e.g. a path that is a directory) must fail the
// whole read instead of being skipped.
func TestReadMessagesUnreadableFileFails(t *testing.T) {
	dir := t.TempDir()
	if _, total, err := ReadMessages([]string{dir}); err == nil {
		t.Fatalf("unreadable file must fail, got total=%d", total)
	}
	if _, _, err := ReadMessages([]string{filepath.Join(dir, "missing.jsonl")}); err == nil {
		t.Error("missing file must fail")
	}
}

func TestRunScannerErrorAbortsUpload(t *testing.T) {
	uploaded := false
	deps := Deps{Upload: func(ctx context.Context, body []byte) error {
		uploaded = true
		return nil
	}}
	// A directory path: os.Stat-level zcode checks pass, but scanning it
	// fails with an IO error, which Run must treat as a failed run.
	if _, err := Run(context.Background(), deps, "zcode", "z1", []string{t.TempDir()}, "", "", false, 0, ""); err == nil {
		t.Fatal("Run must fail on scanner error")
	}
	if uploaded {
		t.Error("upload must not run when reading fails")
	}
}

func TestFindKimiSessionFiles(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) string {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("{}\n"), 0o644)
		return p
	}
	alpha := mk("wdkey1/sess_x/agents/alpha/wire.jsonl")
	beta := mk("wdkey1/sess_x/agents/beta/wire.jsonl")
	mk("wdkey1/other/agents/alpha/wire.jsonl")

	files, err := FindKimiSessionFiles(root, "sess_x")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0] != alpha || files[1] != beta {
		t.Fatalf("files = %v, want [%s %s]", files, alpha, beta)
	}
	if _, err := FindKimiSessionFiles(root, "missing"); err == nil {
		t.Error("missing session should error")
	}
	if _, err := FindKimiSessionFiles(root, ""); err == nil {
		t.Error("empty session id should error")
	}
}

func firstSeq(msgs []Message) int64 {
	if len(msgs) == 0 {
		return 0
	}
	return msgs[0].Seq
}
