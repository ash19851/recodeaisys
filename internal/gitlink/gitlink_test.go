package gitlink

import (
	"os/exec"
	"strings"
	"testing"
)

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestDetect(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q", ".")
	gitCmd(t, dir, "remote", "add", "origin", "git@example.com:u/r.git")

	// No commits yet: repo URL known, HEAD absent.
	if r := Detect(dir, ""); r.RepoURL != "git@example.com:u/r.git" || r.HeadCommit != "" || r.NewCommits != nil {
		t.Fatalf("empty repo: %+v", r)
	}

	gitCmd(t, dir, "commit", "--allow-empty", "-q", "-m", "A")
	head1 := gitCmd(t, dir, "rev-parse", "HEAD")

	// First detection: no lastHead → only HEAD reported.
	r := Detect(dir, "")
	if r.RepoURL != "git@example.com:u/r.git" || r.HeadCommit != head1 || r.NewCommits != nil {
		t.Fatalf("first: %+v", r)
	}

	gitCmd(t, dir, "commit", "--allow-empty", "-q", "-m", "B")
	head2 := gitCmd(t, dir, "rev-parse", "HEAD")

	// Advance: new commits oldest-first, including the new HEAD.
	r = Detect(dir, head1)
	if len(r.NewCommits) != 1 || r.NewCommits[0] != head2 || r.HeadCommit != head2 {
		t.Fatalf("advance: %+v (head1=%s head2=%s)", r, head1, head2)
	}

	// Unchanged HEAD: no new commits.
	if r := Detect(dir, head2); len(r.NewCommits) != 0 {
		t.Fatalf("unchanged: %+v", r)
	}

	// Stale/unknown lastHead: rev-list fails → silently no new commits.
	if r := Detect(dir, strings.Repeat("0123456789abcdef", 4)); len(r.NewCommits) != 0 || r.HeadCommit != head2 {
		t.Fatalf("stale: %+v", r)
	}
}

func assertEmpty(t *testing.T, r Result, what string) {
	t.Helper()
	if r.RepoURL != "" || r.HeadCommit != "" || len(r.NewCommits) != 0 {
		t.Fatalf("%s: %+v", what, r)
	}
}

func TestDetectNonRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	assertEmpty(t, Detect(t.TempDir(), ""), "non-repo")
	assertEmpty(t, Detect("", "abc"), "empty cwd")
}

func TestDetectNoOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q", ".")
	gitCmd(t, dir, "commit", "--allow-empty", "-q", "-m", "A")
	assertEmpty(t, Detect(dir, ""), "no origin")
}
