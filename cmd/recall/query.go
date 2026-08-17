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
	"time"

	"recordaisys/internal/client"
	"recordaisys/internal/config"
)

func cmdSearch(args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	repo := fs.String("repo", "", "filter by repo url")
	commit := fs.String("commit", "", "filter by commit hash prefix")
	agent := fs.String("agent", "", "filter by agent")
	task := fs.String("task", "", "filter by task label")
	q := fs.String("q", "", "full-text search phrase")
	sort := fs.String("sort", "", "sort key: updated_at (default) or started_at")
	order := fs.String("order", "", "sort direction: desc (default) or asc")
	limit := fs.Int("limit", 0, "page size (server default 50, max 200)")
	offset := fs.Int("offset", 0, "page offset")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseReordered(fs, args); err != nil {
		return err
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	vals := url.Values{}
	for k, v := range map[string]string{
		"repo": *repo, "commit": *commit, "agent": *agent, "task": *task, "q": *q,
		"sort": *sort, "order": *order,
	} {
		if v != "" {
			vals.Set(k, v)
		}
	}
	if *limit > 0 {
		vals.Set("limit", strconv.Itoa(*limit))
	}
	if *offset > 0 {
		vals.Set("offset", strconv.Itoa(*offset))
	}
	raw, err := cl.SearchSessions(context.Background(), vals)
	if err != nil {
		return err
	}
	if *asJSON {
		os.Stdout.Write(raw)
		return nil
	}
	var lr client.ListResponse
	if err := json.Unmarshal(raw, &lr); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	if len(lr.Sessions) == 0 {
		fmt.Println("no sessions found")
		return nil
	}
	fmt.Printf("%d session(s)\n", lr.Total)
	for _, s := range lr.Sessions {
		fmt.Printf("  %d\t%s\t%s\t%s\n", s.ID, shortTime(s.UpdatedAt), s.Agent, orDash(s.Title))
		for _, sn := range s.Snippets {
			fmt.Printf("      #%d %s\n", sn.Seq, renderSnippet(sn.Text))
		}
		if s.Task != "" {
			fmt.Printf("      task: %s\n", s.Task)
		}
		if s.RepoURL != "" {
			fmt.Printf("      repo: %s\n", s.RepoURL)
		}
		if s.LatestCommit != "" {
			fmt.Printf("      commit: %s\n", shortCommit(s.LatestCommit))
		}
	}
	return nil
}

// renderSnippet renders the \x01/\x02 snippet markers as visible guillemets
// for terminal output; every other byte passes through unchanged.
func renderSnippet(t string) string {
	t = strings.ReplaceAll(t, "\x01", "「")
	return strings.ReplaceAll(t, "\x02", "」")
}

// cmdProjects lists the repo-grouped view of the user's sessions.
func cmdProjects(args []string) error {
	fs := flag.NewFlagSet("projects", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseReordered(fs, args); err != nil {
		return err
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	raw, err := cl.Projects(context.Background())
	if err != nil {
		return err
	}
	if *asJSON {
		out, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		os.Stdout.Write(out)
		return nil
	}
	if len(raw.Projects) == 0 {
		fmt.Println("no projects found")
		return nil
	}
	fmt.Printf("%d project(s)\n", len(raw.Projects))
	for _, p := range raw.Projects {
		fmt.Printf("  %s\t%d session(s)\tlast activity %s\n", p.RepoURL, p.SessionCount, shortTime(p.LastActivity))
	}
	return nil
}

func shortCommit(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

func cmdGet(args []string) error {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	role := fs.String("role", "", "comma-separated roles to keep (user,assistant,system,tool_call,tool_result)")
	noTools := fs.Bool("no-tools", false, "hide tool_call/tool_result messages")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: recall get <session-id> [--role R1,R2] [--no-tools] [--json]")
	}
	id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("invalid session id %q", fs.Arg(0))
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	raw, err := cl.GetSession(context.Background(), id)
	if err != nil {
		return err
	}
	if *asJSON {
		os.Stdout.Write(raw)
		return nil
	}
	var d client.DetailResponse
	if err := json.Unmarshal(raw, &d); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	d.Messages = filterMessages(d.Messages, *role, *noTools)
	renderSession(os.Stdout, &d)
	return nil
}

// filterMessages applies the --role/--no-tools selections. Empty role keeps
// everything; --no-tools drops tool_call/tool_result after the role filter.
func filterMessages(msgs []client.TranscribedMessage, roles string, noTools bool) []client.TranscribedMessage {
	keep := map[string]bool{}
	for _, r := range strings.Split(roles, ",") {
		if r = strings.TrimSpace(r); r != "" {
			keep[r] = true
		}
	}
	out := msgs[:0:0]
	for _, m := range msgs {
		if len(keep) > 0 && !keep[m.Role] {
			continue
		}
		if noTools && (m.Role == "tool_call" || m.Role == "tool_result") {
			continue
		}
		out = append(out, m)
	}
	return out
}

func renderSession(w io.Writer, d *client.DetailResponse) {
	s := d.Session
	fmt.Fprintf(w, "session %d  %s\n", s.ID, orDash(s.Title))
	fmt.Fprintf(w, "agent %s", s.Agent)
	if s.Task != "" {
		fmt.Fprintf(w, "  task %s", s.Task)
	}
	if s.RepoURL != "" {
		fmt.Fprintf(w, "  repo %s", s.RepoURL)
	}
	fmt.Fprintf(w, "  final %v\n", s.IsFinal)
	if s.Cwd != "" {
		fmt.Fprintf(w, "cwd %s\n", s.Cwd)
	}
	fmt.Fprintf(w, "started %s  updated %s\n", orDash(s.StartedAt), orDash(s.UpdatedAt))
	if len(d.GitLinks) > 0 {
		fmt.Fprintln(w, "links:")
		for _, l := range d.GitLinks {
			note := ""
			if l.Note != nil && *l.Note != "" {
				note = "  " + *l.Note
			}
			fmt.Fprintf(w, "  %d  %s  %s  (%s)%s\n", l.ID, l.CommitHash, l.RepoURL, l.CreatedBy, note)
		}
	}
	fmt.Fprintln(w, "--- transcript ---")
	for _, m := range d.Messages {
		header := fmt.Sprintf("#%d %s", m.Seq, m.Role)
		if m.ToolName != nil && *m.ToolName != "" {
			header += " " + *m.ToolName
		}
		if m.CreatedAt != "" {
			header += "  " + m.CreatedAt
		}
		fmt.Fprintf(w, "[%s]\n%s\n", header, m.Content)
	}
}

func cmdLink(args []string) error {
	fs := flag.NewFlagSet("link", flag.ContinueOnError)
	note := fs.String("note", "", "optional note")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return fmt.Errorf("usage: recall link <session-id> <repo> <commit> [--note N]")
	}
	id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("invalid session id %q", fs.Arg(0))
	}

	cl, err := apiClient()
	if err != nil {
		return err
	}
	var notePtr *string
	if *note != "" {
		notePtr = note
	}
	if err := cl.CreateLink(context.Background(), id, fs.Arg(1), fs.Arg(2), notePtr); err != nil {
		return err
	}
	fmt.Printf("linked session %d → %s@%s\n", id, fs.Arg(1), fs.Arg(2))
	return nil
}

// apiClient builds a client from ~/.recall/config.toml.
func apiClient() (*client.Client, error) {
	cfg, err := config.LoadConfig()
	if err != nil {
		return nil, err
	}
	if cfg.Server == "" {
		return nil, fmt.Errorf("no server configured: create %s/config.toml with server = \"...\" (and token = \"...\")", config.Dir())
	}
	return client.New(cfg.Server, cfg.Token), nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func shortTime(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Local().Format("2006-01-02 15:04")
	}
	return orDash(ts)
}
