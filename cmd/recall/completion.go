package main

import (
	"flag"
	"fmt"
	"os"
)

// cmdCompletion emits a bash or zsh completion script covering the
// subcommands and their common flags (item 29). Hand-written and dumb on
// purpose: no runtime dependency on completion libraries.
func cmdCompletion(args []string) error {
	fs := flag.NewFlagSet("completion", flag.ContinueOnError)
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: recall completion bash|zsh")
	}
	switch fs.Arg(0) {
	case "bash":
		fmt.Fprint(os.Stdout, bashCompletion)
	case "zsh":
		fmt.Fprint(os.Stdout, zshCompletion)
	default:
		return fmt.Errorf("unsupported shell %q (bash or zsh)", fs.Arg(0))
	}
	return nil
}

const subcommands = "serve user token search projects context get link collect ingest hook-prep install uninstall doctor status prune backup completion"

const bashCompletion = `# recall bash completion
_recall() {
	local cur prev cwords opts
	COMPREPLY=()
	cur="${COMP_WORDS[COMP_CWORD]}"
	prev="${COMP_WORDS[COMP_CWORD-1]}"
	case "${COMP_WORDS[1]}" in
		collect)
			opts="--session-id --cwd --transcript-path --task --final --hook-json kimi-code zcode"
			;;
		search)
			opts="--repo --commit --agent --task --q --sort --order --limit --offset --json"
			;;
		get)
			opts="--role --no-tools --json"
			;;
		context)
			opts="--commit --repo --json"
			;;
		token)
			opts="create --user --name --read-only --db"
			;;
		user)
			opts="add --admin --password --db"
			;;
		prune)
			opts="--before"
			;;
		backup)
			opts="--db --out"
			;;
		*)
			opts="` + subcommands + `"
			;;
	esac
	if [[ "$cur" == -* ]]; then
		COMPREPLY=( $(compgen -W "$opts" -- "$cur") )
	else
		COMPREPLY=( $(compgen -W "$opts" -- "$cur") )
	fi
}
complete -F _recall recall
`

const zshCompletion = `#compdef recall
# recall zsh completion
_recall() {
	local -a cmds
	cmds=(
		'serve:start the HTTP server'
		'user:server-local user management'
		'token:issue API tokens'
		'search:search sessions'
		'projects:list repo-grouped projects'
		'context:export sessions of a commit as markdown'
		'get:print a full transcript'
		'link:add a manual git association'
		'collect:parse a local transcript and upload the delta'
		'ingest:POST a full ingest JSON from stdin'
		'hook-prep:stage an agent hook payload'
		'install:one-command setup'
		'uninstall:remove agent wiring'
		'doctor:health check'
		'status:local recording status'
		'prune:delete old sessions'
		'backup:WAL-safe database snapshot'
		'completion:emit a completion script'
	)
	_arguments -C \
		'1: :->cmd' \
		'*:: :->args'
	case $state in
		cmd)
			_describe -t commands 'recall command' cmds
			;;
		args)
			case $words[1] in
				search)
					_arguments '--repo[filter by repo]' '--commit[filter by commit prefix]' \
						'--agent[filter by agent]' '--task[filter by task]' '--q[full-text phrase]' \
						'--sort[updated_at|started_at]' '--order[desc|asc]' \
						'--limit[page size]' '--offset[page offset]' '--json[raw JSON]'
					;;
				get)
					_arguments '--role[roles to keep]' '--no-tools[hide tool messages]' '--json[raw JSON]'
					;;
				context)
					_arguments '--commit[commit hash]' '--repo[repo url]' '--json[raw JSON]'
					;;
				collect)
					_arguments '--session-id[session id]' '--cwd[working dir]' \
						'--transcript-path[transcript file]' '--task[task label]' \
						'--final[mark final]' '--hook-json[read hook payload from stdin]'
					;;
				token)
					_arguments '1:create' '--user[username]' '--name[label]' '--read-only[query-only]' '--db[database path]'
					;;
				user)
					_arguments '1:add' '--admin[make admin]' '--password[password]' '--db[database path]'
					;;
				prune)
					_arguments '--before[RFC3339 cutoff]'
					;;
				backup)
					_arguments '--db[database path]' '--out[output path]'
					;;
			esac
			;;
	esac
}
_recall "$@"
`
