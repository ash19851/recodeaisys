// Command recall is the recordaisys server and admin CLI.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"recordaisys/internal/auth"
	"recordaisys/internal/server"
	"recordaisys/internal/store"
)

const usageText = `usage: recall <command> [flags]

commands:
  serve                          start the HTTP server
  user add <name> [--admin]      create a user (server-local management)
  token create --user <name>     generate an API token for a user
  search --repo R [--commit C] [--agent A] [--q PHRASE] [--json]
                                 search sessions (repo/commit/agent/full-text)
  get <session-id> [--json]      print the full transcript of a session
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
  doctor                         health check (config/server/token/agents/PATH)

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
	}
	log.Printf("recall listening on %s (db %s)", *addr, *dbPath)
	return srv.ListenAndServe()
}

func cmdUser(args []string) error {
	if len(args) == 0 || args[0] != "add" {
		return fmt.Errorf("usage: recall user add <name> [--admin] [--db PATH] [--password PW]")
	}
	fs := flag.NewFlagSet("user add", flag.ContinueOnError)
	dbPath := fs.String("db", "recall.db", "SQLite database path")
	admin := fs.Bool("admin", false, "make the user an admin")
	password := fs.String("password", "", "password (prompted if omitted)")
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
		return fmt.Errorf("usage: recall token create --user <name> [--name LABEL] [--db PATH]")
	}
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	dbPath := fs.String("db", "recall.db", "SQLite database path")
	user := fs.String("user", "", "username to issue the token for")
	name := fs.String("name", "default", "token label")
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
	if _, err := st.CreateAPIToken(u.ID, *name, hash); err != nil {
		return err
	}
	fmt.Printf("token for %q (name=%s):\n%s\n", u.Username, *name, token)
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
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
