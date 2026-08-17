// Command recall is the recordaisys server and admin CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"recordaisys/internal/auth"
	"recordaisys/internal/server"
	"recordaisys/internal/store"
)

const usageText = `usage: recall <command> [flags]

commands:
  serve                          start the HTTP server
  user add <name> [--admin]      create a user (server-local management)
                                 (--password flag may leak into shell
                                  history; prefer the masked prompt)
  token create --user <name>     generate an API token for a user
  search --repo R [--commit C] [--agent A] [--task T] [--q PHRASE] [--sort K] [--order D] [--limit N] [--offset N] [--json]
                                 search sessions (repo/commit/agent/task/full-text)
                                 sort: updated_at (default) | started_at; order: desc | asc
                                 hits show per-session match snippets (#seq + excerpt)
  projects [--json]             list repo-grouped projects (session count, last activity)
  context --commit C [--repo R] [--json]
                                 export compact markdown of all sessions
                                 linked to commit C (paste into agent prompts)
  get <session-id> [--role user,assistant] [--no-tools] [--json]
                                 print the full transcript of a session
  link <session-id> <repo> <commit> [--note N]
                                 add a manual git association
  collect <agent> [--session-id S] [--cwd D] [--transcript-path P] [--final]
                                 parse a local transcript and upload the delta
  ingest                         read a full ingest JSON from stdin and POST it
  hook-prep                      stage an agent hook payload (stdin→stdout),
                                 copying its transcript into ~/.recall/tmp
  install [--server URL] [--token T] [--yes]
                                 one-command setup: config + agent hooks/plugins
  uninstall [--purge]            remove agent wiring precisely (keep the rest)
  doctor                       health check (config/server/token/agents/PATH)
  status [--json]              local overview: wired agents + upload progress
  prune --before DATE          delete sessions not updated since DATE (RFC3339)
  backup [--db PATH] [--out PATH]
                                 WAL-safe snapshot via VACUUM INTO (direct DB)
  completion bash|zsh          emit a shell completion script

CLI config: ~/.recall/config.toml (server, token); state: ~/.recall/state.json
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = cmdServe(os.Args[2:])
	case "user":
		err = cmdUser(os.Args[2:])
	case "token":
		err = cmdToken(os.Args[2:])
	case "search":
		err = cmdSearch(os.Args[2:])
	case "projects":
		err = cmdProjects(os.Args[2:])
	case "context":
		err = cmdContext(os.Args[2:])
	case "get":
		err = cmdGet(os.Args[2:])
	case "link":
		err = cmdLink(os.Args[2:])
	case "collect":
		err = cmdCollect(os.Args[2:])
	case "ingest":
		err = cmdIngest(os.Args[2:])
	case "hook-prep":
		err = cmdHookPrep(os.Args[2:])
	case "install":
		err = cmdInstall(os.Args[2:])
	case "uninstall":
		err = cmdUninstall(os.Args[2:])
	case "doctor":
		err = cmdDoctor(os.Args[2:])
	case "status":
		err = cmdStatus(os.Args[2:])
	case "prune":
		err = cmdPrune(os.Args[2:])
	case "backup":
		err = cmdBackup(os.Args[2:])
	case "completion":
		err = cmdCompletion(os.Args[2:])
	case "help", "-h", "--help":
		fmt.Print(usageText)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", ":8080", "listen address")
	dbPath := fs.String("db", "recall.db", "SQLite database path")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	au, err := auth.NewService(st)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           server.New(st, au).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No ReadTimeout on purpose: a 32MB ingest body legitimately takes
		// minutes on slow uplinks and must not be killed mid-read. The
		// combination below still stops slowloris-style stalls once the
		// headers (and body) have been consumed.
		IdleTimeout:  120 * time.Second,
		WriteTimeout: 10 * time.Minute,
	}
	// Graceful shutdown: finish in-flight ingests before exiting, so
	// docker stop / SIGTERM does not truncate an upload into a "succeeded"
	// from the client's perspective.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Printf("recall listening on %s (db %s)", *addr, *dbPath)
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return nil
}

func cmdUser(args []string) error {
	if len(args) == 0 || args[0] != "add" {
		return fmt.Errorf("usage: recall user add <name> [--admin] [--db PATH] [--password PW]")
	}
	fs := flag.NewFlagSet("user add", flag.ContinueOnError)
	dbPath := fs.String("db", "recall.db", "SQLite database path")
	admin := fs.Bool("admin", false, "make the user an admin")
	password := fs.String("password", "", "password (masked prompt if omitted; note: a flag value can linger in shell history)")
	if err := parseReordered(fs, args[1:]); err != nil {
		return err
	}
	name := fs.Arg(0)
	if name == "" {
		return fmt.Errorf("username required")
	}
	pw := *password
	if pw == "" {
		var err error
		pw, err = promptPassword()
		if err != nil {
			return err
		}
	}
	if pw == "" {
		return fmt.Errorf("password must not be empty")
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := st.CreateUser(name, hash, *admin)
	if err == store.ErrConflict {
		return fmt.Errorf("user %q already exists", name)
	}
	if err != nil {
		return err
	}
	fmt.Printf("user %q created (id=%d, admin=%v)\n", u.Username, u.ID, u.IsAdmin)
	return nil
}

func cmdToken(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return fmt.Errorf("usage: recall token create --user <name> [--name LABEL] [--read-only] [--db PATH]")
	}
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	dbPath := fs.String("db", "recall.db", "SQLite database path")
	user := fs.String("user", "", "username to issue the token for")
	name := fs.String("name", "default", "token label")
	readOnly := fs.Bool("read-only", false, "query-only token: cannot ingest, link, prune or manage")
	if err := parseReordered(fs, args[1:]); err != nil {
		return err
	}
	if *user == "" {
		return fmt.Errorf("--user is required")
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := st.GetUserByUsername(*user)
	if err != nil {
		return fmt.Errorf("user %q not found", *user)
	}
	token, hash, err := auth.GenerateAPIToken()
	if err != nil {
		return err
	}
	if _, err := st.CreateAPITokenFlag(u.ID, *name, hash, *readOnly); err != nil {
		return err
	}
	fmt.Printf("token for %q (name=%s read-only=%v):\n%s\n", u.Username, *name, *readOnly, token)
	fmt.Println("store it now: only the hash is saved on the server")
	return nil
}

// parseReordered parses args with flags gathered before positional arguments,
// so "recall collect kimi-code --session-id S" parses like
// "recall collect --session-id S kimi-code". It consumes the token after a
// non-boolean flag as its value.
func parseReordered(fs *flag.FlagSet, args []string) error {
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			boolFlags["-"+f.Name] = true
			boolFlags["--"+f.Name] = true
		}
	})
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" && a != "--" {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && !boolFlags[a] && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return fs.Parse(append(flags, pos...))
}

func promptPassword() (string, error) {
	fmt.Print("password: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
