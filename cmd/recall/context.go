package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"recordaisys/internal/client"
)

// cmdContext implements "recall context": export every session linked to a
// commit as one compact markdown document, ready to paste into an agent
// prompt. This output format is the prototype for the future MCP server —
// keep it stable.
func cmdContext(args []string) error {
	fs := flag.NewFlagSet("context", flag.ContinueOnError)
	commit := fs.String("commit", "", "commit hash (prefix match) whose sessions to export")
	repo := fs.String("repo", "", "optional repo url to narrow the search")
	asJSON := fs.Bool("json", false, "output raw JSON instead of markdown")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if *commit == "" {
		return fmt.Errorf("usage: recall context --commit C [--repo R] [--json]")
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	vals := url.Values{}
	vals.Set("commit", *commit)
	if *repo != "" {
		vals.Set("repo", *repo)
	}
	vals.Set("limit", "200") // server-side max; a commit rarely spans more
	raw, err := cl.SearchSessions(context.Background(), vals)
	if err != nil {
		return err
	}
	var lr client.ListResponse
	if err := json.Unmarshal(raw, &lr); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}

	sessions := make([]contextSession, 0, len(lr.Sessions))
	for _, s := range lr.Sessions {
		detail, err := cl.GetSession(context.Background(), s.ID)
		if err != nil {
			return fmt.Errorf("fetch session %d: %w", s.ID, err)
		}
		var d client.DetailResponse
		if err := json.Unmarshal(detail, &d); err != nil {
			return fmt.Errorf("parse session %d: %w", s.ID, err)
		}
		sessions = append(sessions, contextSession{
			SessionSummary: s,
			Commit:         matchCommitHash(*commit, d.GitLinks, s.LatestCommit),
			Messages:       d.Messages,
		})
	}

	if *asJSON {
		out, err := json.MarshalIndent(sessions, "", "  ")
		if err != nil {
			return err
		}
		os.Stdout.Write(append(out, '\n'))
		return nil
	}
	renderContextMarkdown(os.Stdout, *commit, sessions)
	return nil
}

// contextSession is one session of the export: its list-row fields plus the
// matched commit hash and the full transcript.
type contextSession struct {
	client.SessionSummary
	Commit   string                       `json:"commit"` // full hash of the matched git_link
	Messages []client.TranscribedMessage  `json:"messages"`
}

// matchCommitHash picks the git_links hash the filter matched (commit
// prefix), falling back to the latest link when links are unavailable.
func matchCommitHash(prefix string, links []client.GitLink, fallback string) string {
	for _, l := range links {
		if strings.HasPrefix(l.CommitHash, prefix) {
			return l.CommitHash
		}
	}
	return fallback
}

// Trimming limits for over-long tool results (runes).
const (
	truncMaxRunes  = 2000
	truncHeadRunes = 800
	truncTailRunes = 400
)

// truncateMiddle clips over-long tool results: keep head and tail, cut the
// middle, and note how many runes were dropped. Only tool_result content is
// trimmed — user/assistant text is the decision context itself.
func truncateMiddle(s string) string {
	r := []rune(s)
	if len(r) <= truncMaxRunes {
		return s
	}
	omitted := len(r) - truncHeadRunes - truncTailRunes
	return string(r[:truncHeadRunes]) +
		"\n[... " + strconv.Itoa(omitted) + " chars omitted ...]\n" +
		string(r[len(r)-truncTailRunes:])
}

// inlineMaxRunes is the size under which a single-line message renders on
// the same line as its role header.
const inlineMaxRunes = 120

func renderContextMarkdown(w io.Writer, commit string, sessions []contextSession) {
	if len(sessions) == 0 {
		fmt.Fprintf(w, "no sessions found for commit %s\n", commit)
		return
	}
	for i, s := range sessions {
		if i > 0 {
			fmt.Fprint(w, "\n---\n\n")
		}
		title := s.Title
		if title == "" {
			title = "(no title)"
		}
		fmt.Fprintf(w, "## Session %d — %s\n\n", s.ID, title)

		meta := "`" + s.Agent + "`"
		if s.Task != "" {
			meta += " · task `" + s.Task + "`"
		}
		if s.RepoURL != "" {
			meta += " · `" + s.RepoURL + "`"
			if s.Commit != "" {
				meta += " @ `" + shortCommit(s.Commit) + "`"
			}
		}
		meta += " · " + shortTime(s.StartedAt) + " → " + shortTime(s.UpdatedAt)
		fmt.Fprintf(w, "%s\n\n", meta)

		for _, m := range s.Messages {
			header := m.Role
			if m.ToolName != nil && *m.ToolName != "" {
				header += " " + *m.ToolName
			}
			content := m.Content
			if m.Role == "tool_result" {
				content = truncateMiddle(content)
			}
			if !strings.ContainsRune(content, '\n') && utf8.RuneCountInString(content) <= inlineMaxRunes {
				fmt.Fprintf(w, "**[%s]** %s\n\n", header, content)
			} else {
				fmt.Fprintf(w, "**[%s]**\n%s\n\n", header, content)
			}
		}
	}
}
