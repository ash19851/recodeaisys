// Package gitlink detects the origin repo URL and new commits of a working
// directory, for automatic session-to-commit association.
package gitlink

import (
	"os/exec"
	"strings"
)

// Result is the git state of a working directory. Zero values mean
// "unavailable, skip silently".
type Result struct {
	RepoURL    string
	HeadCommit string
	NewCommits []string // oldest first, includes HEAD when it advanced
}

// Detect returns the origin URL and HEAD commit of cwd, plus the commits
// between lastHead and HEAD (lastHead exclusive, HEAD inclusive). When
// lastHead is empty only the HEAD is reported. Any git failure yields a
// partial or zero Result without error.
func Detect(cwd, lastHead string) Result {
	var r Result
	if cwd == "" {
		return r
	}
	repo, err := git(cwd, "remote", "get-url", "origin")
	if err != nil {
		return r
	}
	r.RepoURL = repo
	head, err := git(cwd, "rev-parse", "HEAD")
	if err != nil {
		return r
	}
	r.HeadCommit = head
	if lastHead != "" && lastHead != head {
		if out, err := git(cwd, "rev-list", lastHead+".."+head); err == nil {
			lines := nonEmptyLines(out)
			// rev-list prints newest first; store oldest first
			for i := len(lines) - 1; i >= 0; i-- {
				r.NewCommits = append(r.NewCommits, lines[i])
			}
		}
	}
	return r
}

func git(cwd string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
