package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"recordaisys/internal/config"
)

func TestReadHookPayload(t *testing.T) {
	p, err := readHookPayload(strings.NewReader(
		`{"session_id":"s1","cwd":"/w","transcript_path":"/t.jsonl","other":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.SessionID != "s1" || p.Cwd != "/w" || p.TranscriptPath != "/t.jsonl" {
		t.Fatalf("payload = %+v", p)
	}
	if _, err := readHookPayload(strings.NewReader(`not json`)); err == nil {
		t.Error("invalid JSON should error")
	}
}

func TestMergeHook(t *testing.T) {
	hp := hookPayload{SessionID: "hs", Cwd: "/hook", TranscriptPath: "/hook/t"}

	s, c, p := mergeHook("", "", "", hp)
	if s != "hs" || c != "/hook" || p != "/hook/t" {
		t.Fatalf("empty flags should take hook values: %q %q %q", s, c, p)
	}
	s, c, p = mergeHook("fs", "fc", "fp", hp)
	if s != "fs" || c != "fc" || p != "fp" {
		t.Fatalf("explicit flags should win: %q %q %q", s, c, p)
	}
	s, c, p = mergeHook("fs", "", "", hp)
	if s != "fs" || c != "/hook" || p != "/hook/t" {
		t.Fatalf("partial merge wrong: %q %q %q", s, c, p)
	}
}

func TestHookPrepStagesTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)
	src := filepath.Join(t.TempDir(), "transcript.jsonl")
	content := "{\"type\":\"user\",\"content\":\"one\"}\n{\"type\":\"assistant\",\"content\":\"two\"}\n"
	os.WriteFile(src, []byte(content), 0o644)

	in := `{"session_id":"z9","cwd":"/w","transcript_path":` + quoteJSON(src) + `}`
	var out bytes.Buffer
	if err := hookPrep(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}

	var hp hookPayload
	if err := json.Unmarshal(out.Bytes(), &hp); err != nil {
		t.Fatalf("output not JSON: %s", out.String())
	}
	if hp.SessionID != "z9" || hp.Cwd != "/w" {
		t.Errorf("other fields lost: %+v", hp)
	}
	if !strings.HasPrefix(hp.TranscriptPath, config.TmpDir()+string(os.PathSeparator)) {
		t.Fatalf("staged path %q not under %s", hp.TranscriptPath, config.TmpDir())
	}
	if filepath.Base(hp.TranscriptPath) == "transcript.jsonl" {
		t.Errorf("staged name should be unique")
	}
	staged, err := os.ReadFile(hp.TranscriptPath)
	if err != nil || string(staged) != content {
		t.Fatalf("staged copy differs: err=%v len=%d", err, len(staged))
	}
	// original untouched (copy, not move)
	if _, err := os.Stat(src); err != nil {
		t.Errorf("original transcript removed: %v", err)
	}
}

func TestHookPrepPassthrough(t *testing.T) {
	cases := []string{
		`{"session_id":"k1","cwd":"/w"}`,                           // no transcript_path
		`{"session_id":"k1","transcript_path":"/missing/x.jsonl"}`, // unreadable file
		`{"session_id":"k1"`,                                       // invalid JSON
	}
	for _, in := range cases {
		var out bytes.Buffer
		if err := hookPrep(strings.NewReader(in), &out); err != nil {
			t.Fatalf("hookPrep(%q): %v", in, err)
		}
		if out.String() != in {
			t.Errorf("hookPrep(%q) = %q, want passthrough", in, out.String())
		}
	}
	// empty input → no output
	var out bytes.Buffer
	if err := hookPrep(strings.NewReader("   \n"), &out); err != nil || out.Len() != 0 {
		t.Errorf("empty input: out=%q err=%v", out.String(), err)
	}
}

func TestCleanupStaged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)
	if err := os.MkdirAll(config.TmpDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	staged, err := os.CreateTemp(config.TmpDir(), "t.*")
	if err != nil {
		t.Fatal(err)
	}
	staged.Close()
	outside := filepath.Join(t.TempDir(), "keep.jsonl")
	os.WriteFile(outside, []byte("{}\n"), 0o644)

	cleanupStaged([]string{staged.Name(), outside})
	if _, err := os.Stat(staged.Name()); !os.IsNotExist(err) {
		t.Errorf("staged file not removed: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("outside file must not be removed: %v", err)
	}
}

// ---- integration: cmdCollect with --hook-json against a mock server ----

type captureServer struct {
	mu    sync.Mutex
	bodys [][]byte
	srv   *httptest.Server
}

func newCaptureServer(t *testing.T) *captureServer {
	t.Helper()
	c := &captureServer{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodys = append(c.bodys, b)
		c.mu.Unlock()
		w.Write([]byte(`{"session_id":5,"messages_inserted":1}`))
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *captureServer) lastBody(t *testing.T) map[string]any {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.bodys) == 0 {
		t.Fatal("no ingest captured")
	}
	var m map[string]any
	if err := json.Unmarshal(c.bodys[len(c.bodys)-1], &m); err != nil {
		t.Fatalf("captured body not JSON: %s", c.bodys[len(c.bodys)-1])
	}
	return m
}

func setupCollectConfig(t *testing.T, serverURL string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)
	os.WriteFile(filepath.Join(home, "config.toml"),
		[]byte("server = \""+serverURL+"\"\ntoken = \"rk_test\"\n"), 0o600)
}

func withStdin(t *testing.T, s string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(s); err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old })
}

func TestCmdCollectHookJSONKimi(t *testing.T) {
	c := newCaptureServer(t)
	setupCollectConfig(t, c.srv.URL)

	kimi := t.TempDir()
	t.Setenv("KIMI_CODE_HOME", kimi)
	wire := filepath.Join(kimi, "sessions", "wd1", "sess_hk", "agents", "main", "wire.jsonl")
	os.MkdirAll(filepath.Dir(wire), 0o755)
	os.WriteFile(wire, []byte(
		`{"type":"user","content":"hook 集成"}
{"type":"assistant","content":"ok"}
`), 0o644)

	withStdin(t, `{"session_id":"sess_hk","cwd":"/tmp","extra":"ignored"}`)
	if err := cmdCollect([]string{"kimi-code", "--hook-json", "--final"}); err != nil {
		t.Fatal(err)
	}

	body := c.lastBody(t)
	if body["agent"] != "kimi-code" || body["external_session_id"] != "sess_hk" {
		t.Errorf("ids: %v", body)
	}
	if body["final"] != true {
		t.Errorf("final not set: %v", body["final"])
	}
	if body["cwd"] != "/tmp" {
		t.Errorf("cwd from hook JSON missing: %v", body["cwd"])
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages: %v", msgs)
	}
	first := msgs[0].(map[string]any)
	if first["seq"] != float64(1) || first["content"] != "hook 集成" {
		t.Errorf("first message: %v", first)
	}

	st, err := config.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Get("kimi-code/sess_hk"); got.Cursor != 2 || !got.FinalSent {
		t.Errorf("state after hook collect: %+v", got)
	}
}

func TestCmdCollectHookJSONZcode(t *testing.T) {
	c := newCaptureServer(t)
	setupCollectConfig(t, c.srv.URL)

	transcript := filepath.Join(t.TempDir(), "tr.jsonl")
	os.WriteFile(transcript, []byte(
		`{"type":"user","message":{"role":"user","content":"zcode hook"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}
`), 0o644)

	withStdin(t, `{"session_id":"z_h","transcript_path":`+quoteJSON(transcript)+`}`)
	if err := cmdCollect([]string{"zcode", "--hook-json"}); err != nil {
		t.Fatal(err)
	}

	body := c.lastBody(t)
	if body["agent"] != "zcode" || body["external_session_id"] != "z_h" {
		t.Errorf("ids: %v", body)
	}
	if body["final"] != nil {
		t.Errorf("zcode Stop must not set final: %v", body["final"])
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["content"] != "zcode hook" {
		t.Fatalf("messages: %v", msgs)
	}

	st, _ := config.LoadState()
	if got := st.Get("zcode/z_h"); got.Cursor != 2 {
		t.Errorf("state: %+v", got)
	}
}

func TestCmdCollectHookJSONWithStagedTranscript(t *testing.T) {
	// Simulate the full zcode script flow: hook-prep stages the transcript,
	// then collect reads the staged copy (not the already-deleted original).
	home := t.TempDir()
	t.Setenv("RECALL_HOME", home)
	c := newCaptureServer(t)
	setupCollectConfig(t, c.srv.URL)

	original := filepath.Join(t.TempDir(), "gone.jsonl")
	os.WriteFile(original, []byte(`{"type":"user","content":"staged"}`+"\n"), 0o644)

	in := `{"session_id":"z_st","transcript_path":` + quoteJSON(original) + `}`
	var staged bytes.Buffer
	if err := hookPrep(strings.NewReader(in), &staged); err != nil {
		t.Fatal(err)
	}
	os.Remove(original) // temp file cleaned after hook returns

	withStdin(t, staged.String())
	if err := cmdCollect([]string{"zcode", "--hook-json"}); err != nil {
		t.Fatal(err)
	}
	body := c.lastBody(t)
	msgs := body["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["content"] != "staged" {
		t.Fatalf("messages: %v", msgs)
	}

	// staged copy cleaned up after successful upload
	entries, err := os.ReadDir(config.TmpDir())
	if err != nil || len(entries) != 0 {
		t.Errorf("tmp dir not cleaned: %v (%v)", entries, err)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
