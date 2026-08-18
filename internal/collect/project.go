package collect

import (
	"os"
	"path/filepath"
	"strings"

	"recordaisys/internal/gitlink"
)

// MarkerName is the per-project marker file looked up from the working
// directory upward (same discovery pattern as .git). Committing it to the
// repo shares the association across machines and worktrees.
const MarkerName = ".recall.toml"

// FindMarkerProject walks from dir up to the filesystem root looking for a
// .recall.toml marker and returns its `project = "..."` value in normalized
// repo form. Any problem — no marker, unreadable file, no project key —
// yields "".
func FindMarkerProject(dir string) string {
	if dir == "" {
		return ""
	}
	for {
		if v := readMarkerProject(filepath.Join(dir, MarkerName)); v != "" {
			return v
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// readMarkerProject line-parses the marker with the same minimal TOML idiom
// as config.LoadConfig; only the top-level `project` key is understood.
func readMarkerProject(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "project" {
			continue
		}
		return gitlink.NormalizeRepoURL(strings.Trim(strings.TrimSpace(value), `"'`))
	}
	return ""
}
