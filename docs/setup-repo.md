# The setup repo

rigger reads one git repo you own (usually private). Start from [`example/`](../example).

```
manifest.yaml          # required: what can be installed and linked
hosts/<name>.yaml      # written by rigger; edit vars: by hand (rigger keeps them)
brew/*.Brewfile        # anything else is yours: Brewfiles, dotfiles, scripts …
zsh/.zshrc
scripts/install-x.sh
```

Check it any time: `rigger validate` checks the checkout you are in, or the remembered repo from anywhere else; `rigger validate DIR` or `--repo DIR` names one (also runs on every load).

## manifest.yaml

```yaml
version: 1                      # schema version, required
groups: [base, packages, shell] # optional: display order; enforced when present
vars:
  CODE: ~/github.com             # optional path defaults for every machine

profiles:                       # preselections; everything stays toggleable in the TUI
  laptop:
    description: my Mac
    components: [homebrew, core-cli, zsh, git]
    exclude_packages: [some-cask]          # Brewfile entries unpicked by default
  work:
    components: ["@laptop", work-tools]    # "@name" includes another profile
    exclude: [apps]                        # drop components after expansion

unmanaged: [docs, scripts]      # top-level dirs that are not configs (hosts/ is implied)

components:
  - id: zsh                     # [a-z0-9-]
    title: zsh
    group: shell
    description: shown under the list
    platforms: [darwin, linux]  # empty = all
    requires: [core-cli, linux-core]
    brewfile: brew/core.Brewfile
    apt: [zsh, tmux]
    links:
      - {src: zsh/.zshrc, dst: ~/.zshrc}
    seeds:
      - {src: tool/config.toml, dst: ~/.config/tool/config.toml, secrets: [TOOL_TOKEN]}
    layouts:
      src: app-layouts
      dst: "~/Library/Application Support/SomeApp"
      files: [windows.json, "windows/*.json"]
      process: SomeApp
    cmds:
      - name: plugins
        check: test -d ~/.zsh/plugins       # exit 0 = done, run is skipped
        run: zsh/install-plugins.sh         # from the repo root, $RIGGER_REPO set
        sudo: false                         # calls sudo (plain `sudo`, never `sudo -n`)
        tty: false                          # needs the terminal
        secrets: [TOKEN]                    # exported from the secrets file

manual:                         # shown after a run with ✓/✗
  - {path: ~/.ssh/config, note: copy by hand}
```

`vars` values must be `~`, `~/…` or an absolute path, and cannot contain `${…}`. Names match
`[A-Z][A-Z0-9_]*`. `HOME`, `PATH`, `USER`, `SHELL`, `TMPDIR`, `NONINTERACTIVE`, and names beginning
with `RIGGER_`, `SUDO_`, `HOMEBREW_` or `GIT_` are reserved. A variable cannot also be listed as a
secret for a command or seed.

Variables are exported to each command's `check` and `run` environment, and `${NAME}` is expanded
in `dst` paths for `links`, `seeds` and `layouts`. Variables do not expand in `src` paths, seed
templates (which use their declared `${SECRETS}` instead), or `manual:` paths.

Use a stable link when a shared config needs one path but a resource lives in a different location
on each machine. For example, set `CODE` to `~/github.com` by default and override it to `~/code`
on one host, then have a command create `~/.local/share/tool` as a symlink to `$CODE/tool`. Point
the shared config at `~/.local/share/tool`. The config keeps the same path everywhere while the
symlink target follows each host's `CODE` value.

### Actions

| field | does | when the target already exists |
|---|---|---|
| `links` | symlink `dst` → `src` in the repo | a link into the repo's old location (after you moved the repo): relinked, no backup; other file/link/dir: backed up, then linked; a **file** with other content asks: adopt it into the repo, or keep the repo version; `--yes` leaves it once the machine is set up |
| `seeds` | render `src` once into `dst` for tools that rewrite their own config; only the listed `${SECRETS}` are replaced | rigger remembers the hash of its last render: template changed and file untouched → re-rendered; only the file changed → left alone; both → asked about in the TUI and kept elsewhere |
| `brewfile` | `brew bundle` with per-package picks (`HOMEBREW_BUNDLE_*_SKIP`) | casks whose app or font is already on disk count as present and are skipped |
| `apt` | one `apt-get install -y` batch (sudo, or direct as root) | installed packages are skipped |
| `layouts` | `rigger sync` exports app window/workspace files to `src/<host>/` with the home path replaced by `{{RIGGER_HOME}}` | import is offered only when the app has no state yet; refused while `process` runs |
| `cmds` | shell command from the repo root | skipped when `check` exits 0 |

Commands run without a terminal. When one calls `sudo` (Homebrew casks, apt, your own `cmds`),
rigger asks for the password itself, once per run (a masked prompt in the TUI, or on the
terminal for `apply`/`sync`), checks it, and answers later sudo calls from memory. Use plain
`sudo` in `cmds`: `sudo -n` refuses to ask and fails.

Backups go to `~/.local/state/rigger/backups/<timestamp>/`. Nothing is ever deleted; unpicking a component removes nothing (the TUI review lists what you unpicked and the paths it left).

### Platforms

A repo can target macOS only, Linux (Debian/Ubuntu) only, or both. For a single platform, leave
`platforms` out and use only its actions (`brewfile` on macOS, `apt` on Linux), so a Linux-only repo
needs no Homebrew. For both, mark each platform's components, as [`example/`](../example) does:
`laptop` is the Mac profile, `server` the Debian one.

### requires

Picking a component pulls in what it requires ("needed by …" in the TUI). A requirement that does not run on this platform is dropped, so `requires: [core-cli, linux-core]` works on macOS and Linux.

`requires_packages: [pipx]` names Brewfile entries (as written) the component runs. While the component is picked they are installed even if the host excludes them, and the TUI shows them locked as "needed by …".

### Validation

Unique ids, known groups/platforms, every `src`, `brewfile` and repo script exists (a layouts dir may not exist yet), `requires`/profile references exist, no cycles, every `requires_packages` entry is in a Brewfile of the component or one it requires, no `dst` inside another link's `dst` (a seed must never write into a linked repo dir), every top-level dir is used by a component or listed in `unmanaged`.

## hosts/\<name\>.yaml

Written by rigger after a run; edit its `vars:` by hand and rigger keeps those values when it
rewrites the file. Commit it with `rigger sync`. It stores only how this machine differs from its
profile, so components and default excludes you add to the profile later reach every machine on
its next sync.

```yaml
profile: laptop
add: [work-tools]          # picked here on top of the profile
remove: [apps]             # profile components unpicked here
exclude_packages: [fx]     # Brewfile entries unpicked here
include_packages: [zoom]   # profile default excludes picked here anyway
ignore_packages: [steam]   # installed here on purpose, not in any Brewfile
vars:
  CODE: ~/code              # override a manifest default for this machine
```

### Per-machine JSON overrides

Use `overrides:` to keep selected keys in a tracked JSON file different on one machine. For example,
the host file can own `model` in `claude/settings.json`; rigger writes that value locally and its git
clean/smudge filter leaves the shared value in commits and on other machines. `rigger status --json`
reports the owned key names. The filter is configured in this clone's git config and attributes, so
the per-machine value is protected during normal git operations. Accepted risk: a commit made outside
rigger while the filter binary is missing can include this machine's value.

Overrides require a tracked `.json` file under a component link. Keys use dot-separated paths, with
`\.` for a literal dot in a key. Values must be YAML values that map to JSON. See [the full
override behavior](plans/20261030-agentic-first.md#per-machine-keys).

If a pulled manifest or host change moves a variable-expanded destination, rigger applies the
resource at its new path. It leaves the old path in place; rigger never removes old destinations.

`--profile` naming the host's own profile keeps these adds and removes; another profile starts fresh. Components that no longer exist in the manifest are ignored. The older `components: [...]`
full list is still read.

## Outside the repo

| path | holds |
|---|---|
| `~/.config/rigger/state.yaml` | repo path, host name, seed render hashes |
| `~/.config/rigger/secrets.env` | `KEY=value` (0600); a value may be `op://vault/item/field` (1Password CLI) |
| `~/.local/state/rigger/backups/` | everything rigger replaced |

## Agent sessions

Run `rigger skill install` on each machine to install the rigger skill for Claude Code and Codex. It tells agents to edit the live setup repo files rather than linked files under `~`, preserve uncommitted work, use a worktree for feature work, validate manifest changes, and leave commits to `rigger sync` unless asked.

The command writes `SKILL.md` to `~/.claude/skills/rigger/` and `~/.agents/skills/rigger/`. If `~/.claude` or its `skills` directory is linked into the setup repo, the Claude skill is written into that repo and can be shared by committing it with `rigger sync`. The Codex path is not linked by the usual setup, so run the command on every machine where Codex should have the skill.

Rigger marks its file with `<!-- rigger: skill -->`. It updates a marked file on a later install. If either destination already contains an unmarked file, installation stops without changing either file; use `rigger skill install --force` to replace it.

When rigger finds a `manifest.yaml` in the current directory or a parent, it uses that checkout only if no remembered setup repo is available. If the remembered repo still exists, rigger keeps using it and reports that the current directory is another checkout. Pass `--repo DIR` or set `$RIGGER_REPO` to choose a different repo explicitly. If the remembered checkout is gone, running rigger from the moved repo's new location makes it the remembered repo.

### Agents

For example: `{"v":1,"command":"status","state":"done"}`. These `v`, `command` and `state`
fields are shown in the [status golden record](../cmd/rigger/testdata/json/status.json). A status
record describes this host, repo, selection and component state; use it before making sync decisions.
Run `rigger sync --json`
repeatedly until it reaches a final state. A `needs_answers` result means call it again with cumulative
`--answers` (and the same `--repo`, `--host`, and other flags each time); the process exits between
rounds. Options include `commit` or `skip` for changed files, `keep` or `share` for an owned key, and
the choices shown by each question. Answer only what the person's request covers. When unsure about an
owned key, ask the person.

States and exit codes: `done` (0) means the requested work finished; `error` (1) means the command
failed; `needs_answers` (3) means another answered round is needed; `needs_person` (4) means a person
must handle remaining work. An error may provide a suggested command. Show every `needs_person` item
and any suggested fix to the person; do not run them. Accept output only if stdout is exactly one JSON
value; anything else is a failed call. For a long-running call, capture stdout and stderr to files
while it runs in the background, then read the output. Never use `--yes` for the agent loop.

The CLI also provides `rigger filter clean|smudge` for the per-host JSON git filter and `rigger
version` to print the installed version. `askpass` is an internal callback used by rigger and
Homebrew; it is not a setup-repo workflow command.

## Taking local edits back

`rigger adopt <path>` copies a live file into the repo:

- a **seed** (`~/.codex/config.toml`): the template is replaced by the live file with this
  machine's secret values turned back into `${VAR}`; a secret whose value is not in the file is
  reported (its placeholder is gone)
- a **link** that became a real file: the file is copied over the repo version, then linked

Then `rigger sync` shares it.

## Sync

`rigger sync`: export layouts → offer stray Homebrew packages (add to a Brewfile or ignore) → you pick changed files → credential gate (built-in patterns, plus `gitleaks` when installed) → commit `sync(<host>): …` → `git pull --rebase` (a conflict is aborted; live configs never get conflict markers) → apply what other machines added (each listed with why it is picked: its profile, `hosts/<name>.yaml`, or `needed by`; `-n` drops one from this host for good by writing `remove`) → push.

A link that a tool replaced with a real file of other content (`sed -i`, an editor's atomic save) is never relinked silently: `sync` asks to adopt it, keep the repo version (your file goes to a backup, and the backup path is printed) or leave it; `sync --yes` leaves it and says `rigger adopt <path>`. A pull conflict is aborted, and the message names the files and how to finish by hand. Tracked changes you leave out of the commit stay as they are: the pull sets them aside and puts them back. Only when another machine changed one of those same files does sync stop before pulling, naming the file, so the two edits never mix.

Before the commit question, sync warns if a changed linked file replaces a tracked `~/…` path with
this machine's absolute home path. Review the diff and leave that machine-specific change out if it
should not be shared. With `--yes`, sync still prints the warning and commits the file.

ssh runs in batch mode and a pull or push gets 90 s: a passphrase, host-key question, unapproved agent key or dead network fails with the reason instead of hanging.

The checkout is live: links point into it, so it stays on the default branch (`origin/HEAD`, else `main`/`master`). Off it, `sync` refuses and `status`, `apply` and the TUI warn. Do feature work in a `git worktree`.
