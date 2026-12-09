# mdloft

A small local web app to read and edit the markdown around your AI coding agent:
your notes, Claude Code memories, skills, instruction files, message drafts and past sessions.

It is one Go binary with no runtime dependencies. It listens on `127.0.0.1` only.

![Docs view with a Mermaid diagram](docs/screenshots/docs.png)

## Features

- **Docs**: browse a folder of markdown files. Renders tables, task lists and Mermaid diagrams. Edit and delete files in the browser. The page reloads when a file changes on disk.
- **Memory**: browse and edit a Claude Code memory folder. YAML front matter shows as a small table.
- **Skills**: browse, edit and delete skills (`<name>/SKILL.md` folders).
- **Drafting**: keep message drafts that an agent writes through the `mdloft draft` CLI. Edit them, copy them, and see when the agent changes them.
- **Sessions**: search the text of your Claude Code sessions in `~/.claude/projects` and copy a `claude --resume` command.
- **Prompts**: see your global `~/.claude/CLAUDE.md` and every `CLAUDE.md` and `AGENTS.md` in the git repos under a folder.
- Search file names and content in every view.

| Memory | Skills |
|---|---|
| ![Memory view](docs/screenshots/memory.png) | ![Skills view](docs/screenshots/skills.png) |

| Drafting | Sessions |
|---|---|
| ![Drafting view](docs/screenshots/drafts.png) | ![Session search](docs/screenshots/sessions.png) |

![Prompts view](docs/screenshots/prompts.png)

## Install

Requires Go 1.26 or later.

```sh
go install github.com/tino-q/mdloft@latest
```

Optional tools:

- [`rg` (ripgrep)](https://github.com/BurntSushi/ripgrep) for the Sessions search.
- [`glab`](https://gitlab.com/gitlab-org/cli), logged in, for `mdloft draft post`.

## Usage

```sh
mdloft [flags] [folder]
```

`folder` is the Docs folder. The default is the current folder.

| Flag | Default | Meaning |
|---|---|---|
| `-addr` | `127.0.0.1:7645` | Listen address. If the port is taken, mdloft picks a free loopback port. |
| `-memory` | | Claude Code memory folder, for example `~/.claude/projects/<project>/memory`. Adds the Memory view. |
| `-skills` | | Skills folder, for example `~/.claude/skills`. Adds the Skills view. |
| `-drafting` | | Private folder for drafts. mdloft creates it with mode `0700`. Adds the Drafting view. |
| `-prompts` | | Folder to scan for `CLAUDE.md` and `AGENTS.md` files in git repos. |
| `-canonical-host` | | Host name to use, for example `mdloft.test`. Page loads under other names redirect to it. The API answers under every name, so old scripts keep working. `localhost` and IP addresses are not redirected. |
| `-backup-dir` | `backups/deleted` beside the binary | Where deleted files are copied before they are removed. |
| `-cert`, `-key` | | TLS certificate and key. With both, mdloft serves HTTPS. |

Example:

```sh
mdloft -memory ~/.claude/projects/my-project/memory \
       -skills ~/.claude/skills \
       -drafting ~/.local/share/mdloft/drafts \
       -prompts ~/code \
       ~/notes
```

Then open http://127.0.0.1:7645.

## Draft CLI

Agents use the CLI to save messages for you to review. Each command prints JSON.

```sh
mdloft draft create --title "Release note" --file draft.txt   # prints id, hash and link
mdloft draft list
mdloft draft read <id>
mdloft draft update <id> --file draft.txt --expected-hash <hash>
mdloft draft sync <id> --file draft.txt                       # compact diff of your browser edits
mdloft draft post <id> --gitlab https://gitlab.com/<group>/<project>/-/merge_requests/<iid>
```

The CLI talks to `http://127.0.0.1:7645` by default. Use `--url` for another local address: `localhost`, a loopback IP, or a `.test` or `.localhost` name that resolves to loopback.
Run `mdloft draft <command> --help` for all flags.

### Agent skill

[`skills/mdloft-drafts/SKILL.md`](skills/mdloft-drafts/SKILL.md) teaches an agent the draft loop: create, sync your edits, update, copy, and post. Copy the folder into your agent's skills folder, for example `~/.claude/skills/`.

## Security

mdloft is for one user on one machine. It accepts connections from loopback addresses only and rejects cross-origin writes. Do not expose it to a network.

## Development

```sh
go test ./...
go build
```

## License

MIT. See [LICENSE](LICENSE). Bundled [marked](https://github.com/markedjs/marked) and [Mermaid](https://github.com/mermaid-js/mermaid) keep their own MIT licenses.
