package collect

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"recordaisys/internal/gitlink"
)

func writeMarker(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, MarkerName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindMarkerProject(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "sub", "leaf")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	// No marker anywhere.
	if got := FindMarkerProject(nested); got != "" {
		t.Errorf("no marker: got %q, want empty", got)
	}

	// Marker at the tree root is found from a nested dir, normalized.
	writeMarker(t, root, "# comment\nproject = \"git@GitHub.com:Owner/Repo.git\"\n")
	if got := FindMarkerProject(nested); got != "github.com/Owner/Repo" {
		t.Errorf("nested lookup: got %q", got)
	}

	// The nearest marker wins.
	writeMarker(t, filepath.Join(root, "sub"), "project = \"x.com/near/r\"\n")
	if got := FindMarkerProject(nested); got != "x.com/near/r" {
		t.Errorf("nearest marker: got %q", got)
	}

	// Marker without a project key is skipped, falling through to parents.
	writeMarker(t, filepath.Join(root, "sub"), "other = 1\n")
	if got := FindMarkerProject(nested); got != "github.com/Owner/Repo" {
		t.Errorf("keyless marker falls through: got %q", got)
	}

	if got := FindMarkerProject(""); got != "" {
		t.Errorf("empty dir: got %q, want empty", got)
	}
}

func fakeGit(r gitlink.Result) func(cwd, lastHead string) gitlink.Result {
	return func(cwd, lastHead string) gitlink.Result { return r }
}

func TestEnrichPayloadTaskFromEnv(t *testing.T) {
	t.Setenv("RECALL_TASK_ID", "sprint-42")
	p := &Payload{}
	EnrichPayload(p, "", nil)
	if p.Task != "sprint-42" {
		t.Errorf("task = %q, want env value", p.Task)
	}
	// Explicit task always wins.
	p = &Payload{Task: "explicit"}
	EnrichPayload(p, "", nil)
	if p.Task != "explicit" {
		t.Errorf("task = %q, want kept explicit", p.Task)
	}
}

func TestEnrichPayloadGitFill(t *testing.T) {
	p := &Payload{Cwd: "/w"}
	EnrichPayload(p, "h1", fakeGit(gitlink.Result{
		RepoURL: "git@X.com:a/r.git", HeadCommit: "h2", NewCommits: []string{"c1", "h2"},
	}))
	if p.RepoURL != "x.com/a/r" || p.HeadCommit != "h2" {
		t.Errorf("git fields: %+v", p)
	}
	if len(p.NewCommits) != 2 || p.NewCommits[0].CommitHash != "c1" {
		t.Errorf("new_commits: %+v", p.NewCommits)
	}
}

func TestEnrichPayloadNeverOverwrites(t *testing.T) {
	gitCalled := false
	p := &Payload{
		Cwd:        "/w",
		RepoURL:    "x.com/client/r",
		HeadCommit: "clienthead",
	}
	EnrichPayload(p, "", func(cwd, lastHead string) gitlink.Result {
		gitCalled = true
		return gitlink.Result{RepoURL: "x.com/other/r", HeadCommit: "zzz"}
	})
	if gitCalled {
		t.Error("git detection must be skipped when the client provided repo_url")
	}
	if p.RepoURL != "x.com/client/r" || p.HeadCommit != "clienthead" {
		t.Errorf("client values overwritten: %+v", p)
	}
}

func TestEnrichPayloadMarker(t *testing.T) {
	dir := t.TempDir()
	writeMarker(t, dir, "project = \"x.com/logical/proj\"\n")

	// Git finds nothing (non-git dir): marker becomes the project fallback,
	// repo_url stays empty for the server to backfill.
	p := &Payload{Cwd: dir}
	EnrichPayload(p, "", fakeGit(gitlink.Result{}))
	if p.Project != "x.com/logical/proj" || p.RepoURL != "" {
		t.Errorf("marker fallback: %+v", p)
	}

	// Git detects repo A while the marker names logical project B:
	// both are kept — the server links membership in B.
	p = &Payload{Cwd: dir}
	EnrichPayload(p, "", fakeGit(gitlink.Result{RepoURL: "x.com/a/r", HeadCommit: "h"}))
	if p.RepoURL != "x.com/a/r" || p.Project != "x.com/logical/proj" {
		t.Errorf("marker + git: %+v", p)
	}

	// Marker identical to the detected repo adds nothing.
	dir2 := t.TempDir()
	writeMarker(t, dir2, "project = \"git@x.com:a/r.git\"\n")
	p = &Payload{Cwd: dir2}
	EnrichPayload(p, "", fakeGit(gitlink.Result{RepoURL: "x.com/a/r", HeadCommit: "h"}))
	if p.Project != "" {
		t.Errorf("redundant marker should not set project: %+v", p)
	}

	// No cwd: no detection, no marker lookup.
	p = &Payload{}
	EnrichPayload(p, "", func(cwd, lastHead string) gitlink.Result {
		t.Error("git called without cwd")
		return gitlink.Result{}
	})
	if p.Project != "" || p.RepoURL != "" {
		t.Errorf("empty cwd enriched: %+v", p)
	}
}

// Run picks up the project marker when git detection yields nothing.
func TestRunProjectMarker(t *testing.T) {
	dir := t.TempDir()
	writeMarker(t, dir, "project = \"git@x.com:mono/main.git\"\n")

	var bodies [][]byte
	deps := Deps{
		Git:    fakeGit(gitlink.Result{}),
		Upload: func(ctx context.Context, b []byte) error { bodies = append(bodies, b); return nil },
	}
	res, err := Run(context.Background(), deps, "kimi-code", "s1", []string{kimiFixture}, dir, "", false, 0, "")
	if err != nil || !res.Uploaded {
		t.Fatalf("run: %+v err=%v", res, err)
	}
	var p Payload
	if err := json.Unmarshal(bodies[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Project != "x.com/mono/main" || p.RepoURL != "" {
		t.Errorf("payload: %+v", p)
	}
}
