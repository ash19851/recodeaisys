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

func TestNormalizeRepoURL(t *testing.T) {
	cases := []struct{ in, want string }{
		// scp syntax
		{"git@github.com:u/r.git", "github.com/u/r"},
		{"git@GitHub.com:u/r", "github.com/u/r"},
		{"github.com:u/r.git", "github.com/u/r"},
		// https / http
		{"https://github.com/u/r.git", "github.com/u/r"},
		{"https://github.com/u/r", "github.com/u/r"},
		{"https://GitHub.com/u/r.git/", "github.com/u/r"},
		{"http://github.com/u/r", "github.com/u/r"},
		// ssh with userinfo
		{"ssh://git@github.com/u/r.git", "github.com/u/r"},
		{"ssh://github.com/u/r.git", "github.com/u/r"},
		// git scheme
		{"git://github.com/u/r.git", "github.com/u/r"},
		// already canonical stays put
		{"github.com/u/r", "github.com/u/r"},
		// trailing noise
		{"github.com/u/r/", "github.com/u/r"},
		{"github.com/u/r.git/", "github.com/u/r"},
		{"github.com/u/r//", "github.com/u/r"},
		// host lowercase, path case preserved
		{"git@GitLab.example.COM:Group/MixedCase.git", "gitlab.example.com/Group/MixedCase"},
		{"https://gitlab.example.com/Group/MixedCase", "gitlab.example.com/Group/MixedCase"},
		// deeper paths and ports pass through
		{"https://github.com/u/r/tree/main", "github.com/u/r/tree/main"},
		{"git@github.com:22/u/r.git", "github.com/22/u/r"}, // port folded (documented limit)
		// non-URL-ish input: trimmed like everything else
		{"  github.com/u/r.git  ", "github.com/u/r"},
		{"", ""},
		{"   ", ""},
	}
	for _, c := range cases {
		if got := NormalizeRepoURL(c.in); got != c.want {
			t.Errorf("NormalizeRepoURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// Equivalence classes: all spellings of one repo must collide.
	for _, group := range [][]string{
		{"git@github.com:u/r.git", "https://github.com/u/r.git", "ssh://git@github.com/u/r", "GitHub.com/u/r"},
		{"git@x.io:a/b.git", "https://X.io/a/b/", "x.io/a/b"},
	} {
		first := NormalizeRepoURL(group[0])
		for _, s := range group[1:] {
			if NormalizeRepoURL(s) != first {
				t.Errorf("spellings of one repo diverge: %q → %q vs %q → %q",
					group[0], first, s, NormalizeRepoURL(s))
			}
		}
	}
}

func TestDetect(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q", ".")
	gitCmd(t, dir, "remote", "add", "origin", "git@example.com:u/r.git")

	// No commits yet: repo URL known, HEAD absent.
	if r := Detect(dir, ""); r.RepoURL != "example.com/u/r" || r.HeadCommit != "" || r.NewCommits != nil {
		t.Fatalf("empty repo: %+v", r)
	}

	gitCmd(t, dir, "commit", "--allow-empty", "-q", "-m", "A")
	head1 := gitCmd(t, dir, "rev-parse", "HEAD")

	// First detection: no lastHead → only HEAD reported.
	r := Detect(dir, "")
	if r.RepoURL != "example.com/u/r" || r.HeadCommit != head1 || r.NewCommits != nil {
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
