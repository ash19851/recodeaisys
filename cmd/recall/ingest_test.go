package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"recordaisys/internal/config"
)

// initGitRepo makes dir a git repo with an origin remote and one commit.
func initGitRepo(t *testing.T, dir, origin string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("remote", "add", "origin", origin)
	run("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
}

// The opencode plugin path: the payload carries only cwd, so cmdIngest must
// enrich it with detected git state before posting, and persist HEAD in
// state.json for the next incremental run.
func TestCmdIngestEnrichesGit(t *testing.T) {
	c := newCaptureServer(t)
	setupCollectConfig(t, c.srv.URL)

	dir := t.TempDir()
	initGitRepo(t, dir, "git@GitHub.com:Octo/Hello.git")

	withStdin(t, `{"agent":"opencode","external_session_id":"oc1","cwd":`+quoteJSON(dir)+
		`,"messages":[{"seq":1,"role":"user","content":"hi"}]}`)
	if err := cmdIngest(nil); err != nil {
		t.Fatal(err)
	}

	body := c.lastBody(t)
	if body["repo_url"] != "github.com/Octo/Hello" {
		t.Errorf("repo_url = %v, want normalized origin", body["repo_url"])
	}
	head, _ := body["head_commit"].(string)
	if len(head) != 40 {
		t.Errorf("head_commit = %v, want a full hash", body["head_commit"])
	}

	st, err := config.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Get("opencode/oc1"); got.Head != head || got.Cursor != 1 {
		t.Errorf("state after ingest: %+v, want head=%s cursor=1", got, head)
	}
}

// Non-git cwd with a .recall.toml marker: the project field is set while
// repo_url stays empty for the server to backfill; task comes from the env.
func TestCmdIngestMarkerFallback(t *testing.T) {
	c := newCaptureServer(t)
	setupCollectConfig(t, c.srv.URL)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".recall.toml"),
		[]byte("project = \"x.com/logical/proj\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECALL_TASK_ID", "job-7")

	withStdin(t, `{"agent":"opencode","external_session_id":"oc2","cwd":`+quoteJSON(dir)+
		`,"messages":[{"seq":1,"role":"user","content":"hi"}]}`)
	if err := cmdIngest(nil); err != nil {
		t.Fatal(err)
	}

	body := c.lastBody(t)
	if body["project"] != "x.com/logical/proj" {
		t.Errorf("project = %v", body["project"])
	}
	if body["repo_url"] != nil {
		t.Errorf("repo_url should stay unset, got %v", body["repo_url"])
	}
	if body["task"] != "job-7" {
		t.Errorf("task = %v, want env value", body["task"])
	}

	st, _ := config.LoadState()
	if got := st.Get("opencode/oc2"); got.Task != "job-7" {
		t.Errorf("state task = %q, want persisted", got.Task)
	}
}

// Client-provided fields are never overwritten, and bodies without the
// minimal ids are posted untouched (transparent pipe).
func TestCmdIngestPassthrough(t *testing.T) {
	c := newCaptureServer(t)
	setupCollectConfig(t, c.srv.URL)

	dir := t.TempDir()
	initGitRepo(t, dir, "git@github.com:o/detected.git")

	withStdin(t, `{"agent":"opencode","external_session_id":"oc3","cwd":`+quoteJSON(dir)+
		`,"repo_url":"x.com/client/r","messages":[{"seq":1,"role":"user","content":"hi"}]}`)
	if err := cmdIngest(nil); err != nil {
		t.Fatal(err)
	}
	if body := c.lastBody(t); body["repo_url"] != "x.com/client/r" {
		t.Errorf("client repo_url overwritten: %v", body["repo_url"])
	}

	raw := `{"agent":"a","custom_unknown":"kept-by-server?no-but-pipe-stays-raw"}`
	withStdin(t, raw)
	if err := cmdIngest(nil); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	got := string(c.bodys[len(c.bodys)-1])
	c.mu.Unlock()
	if got != raw {
		t.Errorf("body without session id was rewritten: %s", got)
	}
}
