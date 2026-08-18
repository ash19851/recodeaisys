package collect

import (
	"os"

	"recordaisys/internal/gitlink"
)

// EnrichPayload fills empty fields of an inbound ingest payload from the
// local environment: task from RECALL_TASK_ID, and git state detected from
// cwd — falling back to a .recall.toml project marker when git yields
// nothing, or adding the marker as a logical project when it differs from
// the detected repo. Client-provided values always win: enrichment never
// overwrites a non-empty field.
//
// Used by "recall ingest", whose senders (the opencode plugin, manual JSON)
// report cwd but never run git detection themselves.
func EnrichPayload(p *Payload, lastHead string, git func(cwd, lastHead string) gitlink.Result) {
	if p.Task == "" {
		p.Task = os.Getenv("RECALL_TASK_ID")
	}
	if p.Cwd == "" {
		return
	}
	if p.RepoURL == "" && git != nil {
		g := git(p.Cwd, lastHead)
		if repo := gitlink.NormalizeRepoURL(g.RepoURL); repo != "" {
			p.RepoURL = repo
			p.HeadCommit = g.HeadCommit
			for _, c := range g.NewCommits {
				p.NewCommits = append(p.NewCommits, Commit{RepoURL: repo, CommitHash: c})
			}
		}
	}
	if marker := FindMarkerProject(p.Cwd); marker != "" && marker != p.RepoURL {
		p.Project = marker
	}
}
