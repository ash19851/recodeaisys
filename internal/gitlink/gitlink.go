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
// partial or zero Result without error. The repo URL is reported in its
// normalized form (see NormalizeRepoURL).
func Detect(cwd, lastHead string) Result {
	var r Result
	if cwd == "" {
		return r
	}
	repo, err := git(cwd, "remote", "get-url", "origin")
	if err != nil {
		return r
	}
	r.RepoURL = NormalizeRepoURL(repo)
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

// NormalizeRepoURL canonicalizes a git remote URL so that equivalent spellings
// compare equal: scp syntax (git@host:path), https/ssh/git/http schemes,
// optional userinfo, a trailing ".git", and trailing slashes all fold to
// "host/owner/repo" with a lowercase host. Path segments keep their case
// (GitHub repos are case-sensitive). Non-URL-ish input passes through the
// same trimming rules unchanged.
//
// Known limits: an ssh URL with an explicit port (ssh://git@host:22/path)
// is indistinguishable from scp syntax once the scheme is gone, so the port
// is folded into the path — the same trade-off git's own URL parser makes.
//
// Legacy rows written before normalization are NOT backfilled: they keep
// their raw stored form and only match filters that normalize to exactly
// that raw string.
func NormalizeRepoURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	// Strip "scheme://".
	if i := strings.Index(u, "://"); i > 0 {
		u = u[i+3:]
	}
	// Strip "user@" before the first slash (e.g. ssh://git@github.com/…).
	if i := strings.LastIndex(u, "@"); i >= 0 {
		if slash := strings.Index(u, "/"); slash < 0 || i < slash {
			u = u[i+1:]
		}
	}
	// scp syntax "host:path" (colon before any slash) → "host/path".
	if i := strings.Index(u, ":"); i > 0 {
		if slash := strings.Index(u, "/"); slash < 0 || i < slash {
			u = u[:i] + "/" + u[i+1:]
		}
	}
	// Lowercase the host (first segment) only.
	if i := strings.Index(u, "/"); i > 0 {
		u = strings.ToLower(u[:i]) + u[i:]
	} else {
		u = strings.ToLower(u)
	}
	u = strings.TrimRight(u, "/")
	if strings.HasSuffix(u, ".git") {
		u = strings.TrimRight(u[:len(u)-4], "/")
	}
	return u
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
