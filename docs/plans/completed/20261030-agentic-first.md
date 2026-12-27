# Agentic first

## Overview
- An agent in a harness can steer rigger end to end: read state as JSON, get rigger's questions as JSON, answer them, and let rigger commit, pull, apply and push. Today output is text for people, an agent's only way through `sync` is `--yes` (commits every change, skips every question), and the agent skill tells agents not to run `sync` or `apply`.
- `--json` on `status`, `apply`, `sync`, `adopt` and `validate`: one record on stdout, a versioned schema, stable exit codes, progress in a run log.
- `sync --json` works in rounds: it runs until it needs an answer, exits with a `needs_answers` record, and the agent calls again with `--answers`. Nothing stays running.
- Per-machine keys: a host file owns some keys of a shared JSON file (`claude/settings.json`: `model`, `effortLevel`), so each machine keeps its own value and those keys never show as changes or conflicts in `sync`.
- Two smaller items ride along: a third-party tap that fails `brew tap` on a fresh Mac is retried, and the README explains how a new file reaches every machine.
- Closes: #64 (`docs/backlog/per-machine-keys-in-shared-json.md`), #60 (`docs/backlog/brew-tap-fails-first-run-on-fresh-mac.md`), #65 (`docs/backlog/readme-adding-files-flow.md`).
- Ships as v0.2.0, before the sync TUI (v0.3.0).

## Decisions
- The agent drives the whole loop; the person steps in only for sudo and secrets (2026-10-30).
- Rounds, not a held-open process or an MCP server: an agent's shell tool runs a command and reads what it printed. State comes from git, so a killed session loses nothing and a repeat call is safe (2026-10-30).
- Part of the work needing sudo or a secret: finish the rest, push, and end with `needs_person` listing each component, what it needs and the exact command. The sudo password and secret values never appear in a record (2026-10-30).
- No new permission setting: asking the agent to sync is the permission; the skill tells the agent to ask the person for any pick the request does not cover (2026-10-30).
- Agentic before the sync TUI: both need `internal/syncflow`, and JSON is the smaller front end (2026-10-30).
- A component that fails for any other reason also ends the run in `needs_person`, never in `done`: exit 0 means everything asked for happened.
- `apply --json` asks about replaced links in rounds, as text `apply` asks at its prompt (since 0.1.3); `--yes` keeps leaving the file as it is with a warning.
- `sync` keeps both-changed seeds without asking, in both modes, as today.
- File questions offer `commit` and `skip` in 0.2.0, the names the sync TUI plan uses (`DecideFiles`); `discard` and `ignore` come with the TUI in 0.3.0 and are added to the JSON options then (2026-12-04).
- Per-machine keys ship in 0.2.0, with the JSON question, not in a separate 0.1.x (the person, 2026-12-04).
- Per-machine keys use a git clean/smudge filter, not a rewrite of the staged blob during `sync`. The live file is the repo file (a whole directory is linked), so a rewritten blob leaves the tree dirty, and `Pull` then stops with `UncommittedError` on every file the remote also changed (`internal/syncer/syncer.go:422-436`): the same stop as today. With a filter, git compares cleaned content, so an owned key is not a change. git can still mark an owned file stat-dirty when its size changes (`status` says modified, `diff` says nothing, `pull --rebase` refuses), so rigger restats owned paths first (2026-12-04).
- No model call inside rigger to decide "keep for this machine or share": the file can hold tokens (`env`), host names and home paths, and rigger is public. A rule gives the default; an agent that drives `sync --json` answers the question with its own context (2026-12-04).

## Context (from discovery)
- `cmd/rigger/sync.go:24-131` `sync`: refuses without a terminal or `--yes` (sync.go:34), guards (host file, `repo.ReadHead` branch guard, sync.go:47), `exportLayouts` and `dropRetiredLayouts` (sync.go:53-56), `handleStrays` (darwin), `HomePathWarnings`, `pickFiles` (sync.go:655), `sy.Commit`, `c.pull` (sync.go:350), `ErrConflict` with `conflictFix` (sync.go:94, 692), reopen session, `applyFromRepo` (sync.go:142), `Push`. A failed or skipped component makes sync exit 1 after the push (`syncNotFinished`, sync.go:133).
- 0.1.4 added two questions: `dropRetiredLayouts` (sync.go:461, "drop this machine's snapshot files of a layouts component the remote removed", default yes), and in `c.pull` an `UncommittedError` (files left out of the commit that the remote also changed) asks "drop your edits to them and take the repo's version?" (default no), then `Discard` and a second `Pull` (sync.go:350-379).
- `pickFiles` prints each change with `Change.State()` in words (new, changed, deleted, renamed, copied, conflict; `internal/syncer/syncer.go:37`), not porcelain codes.
- `applyFromRepo`: pending = not settled, not offer-only, not needs-secret (sync.go:147-155); needs-secret components are only named, so their dependents still run. `askApply` (sync.go:246), `DropFromHost` and a commit of the host file (sync.go:181-197), then `StartAskpass` (sync.go:201), then `decideReplacedLinks` (sync.go:206, apply.go:154).
- `exportLayouts` rewrites the snapshot from live files on every run (`internal/action/layouts.go:81`) and prints to stdout (sync.go:422-424).
- stdout writers to move under `--json`: `warnHead` (sync.go:493), `exportLayouts`, `printEvent` (sync.go:335) and the prompts, the `log:` line (apply.go:78), `origin switched` (apply.go:124), adopt (adopt.go:41,43). `noteElsewhere` is on stderr. Without a terminal and with no command, `run` returns the usage text (main.go:70-72); flag errors, positional stops (`sync foo --json`) and `-h` produce no record. `validate` takes `[DIR]` (main.go:115).
- `cmd/rigger/apply.go`: `--yes`, `--dry-run`, a y/n `confirm` (apply.go:70); `decideReplacedLinks` asks adopt/keep/leave unless `--yes` (apply.go:92, 162). `status.go` exits 1 when anything is pending, the one machine signal today.
- `docs/plans/20261027-sync-tui.md` designs `internal/syncflow` (on PR #55's branch: `DecideFiles` with commit/skip/discard/ignore); its Task 1 moves here. The repo lock designed in `docs/plans/20261008-background-sync.md` (`syscall.Flock`) moves here too.
- Sudo: `Session.StartAskpass(ask)` takes the callback (app.go:570); `terminalPassword` (apply.go:196) returns false without a terminal. A refused helper is called once, sudo exits 1, and the failure text is generic (`internal/action/cmd.go:63`), so only the callback can tell a refusal from a real failure. `/usr/bin/sudo` by absolute path, or `sudo -n`, never reaches the helper. As root `StartAskpass` is a no-op (app.go:571). `engine.NeedsSudo` says what *may* need sudo; most casks do not.
- One failed action ends its component, and its dependents are skipped (`internal/engine/apply.go:49-55, 70-78`).
- Secrets: `engine.MissingSecrets` gives names. An `op://` value counts as set (`internal/action/secrets.go:65`); `op read` runs with no timeout (app.go:204-210), so a signed-out `op` fails `Plan`.
- Leaks through text: a cmd's `name` is optional and `Label()` falls back to `Run` (cmd.go:20), so `run` text reaches `Summary` (`internal/engine/engine.go:197-199`) and errors; `Line` events carry `"$ " + Run` and command output; `op read failed: <output>` (app.go:210) and git output reach errors. `ErrLeak` keeps up to 8 characters of a match (`redact`, syncer.go:373, called at 356), and gitleaks' default output has no file or rule.
- Children run in their own session (`internal/sh/sh.go:116`) and only `os.Interrupt` is handled (main.go:51): SIGTERM ends rigger with no record and leaves `brew` running.
- No lock exists: `Local.Save` (`internal/state/state.go:46`) and `Session.Save` (app.go:341) write from a stale snapshot.
- `internal/skill/SKILL.md` "Running rigger" and "New config or package" are the rules to replace.
- Host file: `state.HostFile` (`internal/state/state.go:50-66`); host `vars` are validated at session open by `mergeHostVars` (app.go:173, called at 108 and 164), the pattern for `overrides`. `rigger validate` sees only the manifest.
- `Pull` (`syncer.go:422-458`): `pull --rebase --autostash` only when the remote did not change the dirty files, else `UncommittedError`; a conflict is aborted (`ConflictError`, syncer.go:386). The conflict seen most often: `claude/settings.json`, which Claude Code rewrites on every machine (`model`, `effortLevel`, plugin paths).
- Taps: `Brew.Apply` runs `brew trust --tap <taps>` then `brew bundle install` (`internal/action/brew.go:375-399`). Homebrew 7 validates a whole tap on `brew tap`; a tap with a formula that has no Linux url fails the first time with "invalid syntax in tap!", and a rerun passes.
- README "Common tasks" (README.md:118-129): "track a new config file" is one line; "sort out a sync conflict" sends the person to git.

## Development Approach
- **testing approach**: Regular (code first, then tests in the same task)
- complete each task fully; **all tests must pass before the next task**; update this plan when scope changes
- conventions: consumer interfaces in `dependency.go` + mockgen; test helpers take `*testing.T` first and call `t.Helper()`; shared helpers in `internal/testutil`; e2e in `tests/`.

## Testing Strategy
- **unit (syncflow)**: a scripted `Asker`: every answer path `sync_test.go` covers today (commit some files and skip the rest, stray to Brewfile/ignore/later, drop retired layouts or keep them, drop clashing edits or keep them, apply some, drop one, prerequisite included, replaced link adopt/keep/leave), and conflict, uncommitted and no-answer errors unchanged.
- **unit (json)**: golden records in `cmd/rigger/testdata/json/`; stdout is exactly one JSON value on success, on every error, on flag errors and on usage errors; an unnamed cmd holding a split token (`"ghp_" + "…"`) is scrubbed from `summary`, `steps`, `error` and `person`; no secret value anywhere.
- **unit (rounds, `cmd/rigger`, with an injected env so a fake brew works on both OSes)**: layouts, strays, keys, files, clash, incoming in that order; `later` strays not asked again within a sync; a file edited between rounds is a new question; a new file between rounds is asked; a settled component's answer is stale and ignored; a repeat call after a kill at each point (after `AddToBrewfile`, after the commit, mid-apply); a changing layout file does not change a round's questions; an invalid value gives `invalid_answers` with the questions; push failure after a partial apply keeps `applied` and `person`.
- **unit (person)**: refused and failed → `sudo`; refused and done (`sudo x || true`) → a note; failed and not refused → `failed`; a dependent of each, a dependent of a missing secret; an `op` failure.
- **unit (keys)**: `jsonkeys` set/delete/get on raw bytes keep every other byte (order, spaces, trailing newline); nested and escaped paths; a missing key; invalid JSON is an error, not a rewrite. The filter: clean puts HEAD's value back and removes an owned key HEAD does not have; smudge writes the host's values; a file with no owned keys passes through byte for byte. Git, in a temp repo: `git status`, `Changes` and `Pull` (with `--no-autostash`, and with `--autostash` plus a dirty non-owned edit) see nothing when an owned value of a *different byte length* differs; a commit of only that file is not an error; the first owner's attributes line leaves the file clean; a missing filter binary; `--host` differing from the remembered host; the gate refuses a half-written owned file.
- **unit (tap)**: a fake runner whose first `brew tap` fails with "invalid syntax in tap" passes on the retry; a second failure is returned; a tap already present is not tapped again.
- **e2e** (`tests/`, stray-free): an agent's loop over a bare remote with no terminal and stdout and stderr captured together as well as apart: a partial commit, an incoming component, `done`; a cmd running `"$SUDO_ASKPASS" prompt` ends in `needs_person` with the rest applied and pushed; a missing secret likewise; a SIGTERM during a slow cmd leaves a record and no surviving child, and a repeat call after it is clean. Two machines on one remote, each owning `model` in a shared JSON file with its own value, both edit it and sync in turn: no conflict, each keeps its value, a shared key changed on one reaches the other, and a pull that changes a shared key keeps this machine's live owned value.

## Progress Tracking
- mark completed items with `[x]` immediately; ➕ for new tasks; ⚠️ for blockers

## Solution Overview
- **One flow, several front ends.** `internal/syncflow` holds the sequence; every question goes through `Asker`, progress through `Reporter`. Prompts are today's code behind `Asker`. The JSON front end is an `Asker` that answers from `--answers` and stops the flow with `ErrNeedAnswers` when it has none.
- **Stop means stop.** The flow returns at the first step with an unanswered question; everything before it has happened (a commit stays made, a stray's Brewfile line stays written, a changed mind is not undone), everything after has not. The next call re-derives its place from the repo.
- **Answers accumulate, per item.** Each call carries all answers so far, each keyed by one item: a file with its content hash, a component, a stray, a link, a key. A settled item goes stale and is ignored; an edited or new item is a new question. Nothing left out is confused with something new.
- **`--json` is a mode.** `run` pre-scans the args and moves human output off stdout: progress goes to a run log whose path is in every record, stderr carries at most one line per step, and one writer emits the record once, after the command returns, whatever happened. It never reads a prompt and never needs a terminal. `--json` with `--yes` is an error.
- **One scrub.** The record writer passes every string through the credential patterns, URL userinfo removal and the known secret values. `Line` text never enters a record.
- **Owned keys are invisible to git.** A filter between the live file and git puts the committed value back for keys the host owns; the host file holds this machine's values, and `apply` writes them into the file.

## Technical Details

### Record
```json
{"v": 1, "command": "sync", "state": "needs_answers", "log": "~/.local/state/rigger/logs/….log", "questions": [ … ]}
```
- `state`: `done`, `needs_answers`, `needs_person`, `error`. Every record has `v`, `command`, `state`, and `log` once a run log exists.
- exit codes: 0 `done`, 1 `error`, 3 `needs_answers`, 4 `needs_person`. `status --json` exits 0 when it could read the state and says what is pending in the record; its text form keeps exit 1. A panic stays exit 2 with no record, and SIGKILL leaves none: the skill says output that is not one JSON value is a failure.
- errors: `{"state":"error","error":{"kind":"conflict","message":"…","files":[…],"fix":["git -C … pull --rebase", …]}}`. Kinds: `conflict`, `uncommitted`, `rebase_in_progress`, `no_answer` (ssh or network timed out), `leak`, `off_default_branch`, `no_host`, `no_profile`, `invalid_answers` (with `questions`), `invalid_overrides`, `busy`, `usage`, `other`. `fix` is for the person: the skill says show it, do not run it. `leak` holds `file` and `rule`, never a snippet (`LeakError{File, Rule}`; gitleaks through its JSON report).
- `error` after work has happened keeps `applied` and `person`.

### sync rounds
```
$ rigger sync --json
{"v":1,"command":"sync","state":"needs_answers","step":"strays","questions":[
  {"id":"stray:brew:gifski","kind":"stray","text":"Highest-quality GIF encoder",
   "options":[{"value":"apps","file":"brew/apps.Brewfile","profiles":["personal"],"here":true},
              {"value":"ignore"},{"value":"later"}]}]}                                     # exit 3
$ rigger sync --json --answers '{"stray:brew:gifski":"apps"}'
{"…","step":"keys","questions":[
  {"id":"key:claude/settings.json#model@4be1a07","kind":"owned_key","path":"claude/settings.json","key":"model",
   "here":"\"opus\"","repo":"\"fable\"","why":"another machine owns this key","default":"keep","options":["keep","share"]}]}
$ rigger sync --json --answers '{…,"key:claude/settings.json#model@4be1a07":"keep"}'
{"…","step":"files","questions":[
  {"id":"file:brew/apps.Brewfile@9f3a1c2","kind":"file","path":"brew/apps.Brewfile","state":"changed","options":["commit","skip"]},
  {"id":"file:zsh/.zshrc@77d0e41","kind":"file","path":"zsh/.zshrc","state":"changed","options":["commit","skip"]}]}
$ rigger sync --json --answers '{…,"file:brew/apps.Brewfile@9f3a1c2":"commit","file:zsh/.zshrc@77d0e41":"skip"}'
{"…","step":"incoming","questions":[
  {"id":"component:dev","kind":"component","title":"Dev toolchains","why":"in profile personal, which this machine uses",
   "steps":["install node@22 (brew/dev.Brewfile)"],"options":["apply","drop","later"]},
  {"id":"link:~/.zshrc","kind":"replaced_link","options":["adopt","keep","leave"]}]}
$ rigger sync --json --answers '{…,"component:dev":"apply","link:~/.zshrc":"leave"}'
{"v":1,"command":"sync","state":"done","applied":["dev"],"left":["~/.zshrc"],"dropped":[],"uncommitted":["zsh/.zshrc"],"pushed":true,"ahead":0}   # exit 0
```
- Steps in order: `layouts` (retired), `strays`, `keys`, `files`, `clash`, `incoming`.
- Ids and values: `layouts:<dir>` (`drop`, `keep`; default `drop`), `stray:<kind>:<name>` (a Brewfile value, `ignore`, `later`), `key:<path>#<key>@<short hash of this machine's value>` (`keep`, `share`), `file:<path>@<short content hash>` (`commit`, `skip`), `clash:<path>@<short content hash>` (`discard`, `keep`; default `keep`: a skipped file the remote also changed), `component:<id>` (`apply`, `drop`, `later`), `link:<dst>` (`adopt`, `keep`, `leave`). A value outside its options is `invalid_answers`, with the current questions repeated. A question's `default` is what the text prompt takes on enter; the agent still answers it.
- File questions carry `state` from `Change.State()`; a rename adds `from`.
- `--answers`: inline when the value starts with `{`, `-` for stdin.
- Layouts export only on a call with no `--answers`, so a running app cannot change the questions between rounds.
- `clash` is asked after the commit and before the pull: the flow checks for files the remote also changed first, so the round stops before git touches anything.
- `Asker.DecideIncoming` takes components and replaced links together, before anything is written or askpass starts. The prompt `Asker` still asks them in today's order, so its output does not change. A pending prerequisite of an applied id comes along and is reported; a `drop` that is someone's prerequisite is refused in `not_dropped`.
- `--no-push`, `--only`, `--profile`, `--host` are repeated each round; the skill says so. `pushed:false` with `ahead` says what did not go out.
- Guards are `error` records. Nothing to ask: one call goes straight to `done`.

### needs_person
```json
{"v":1,"command":"sync","state":"needs_person","pushed":true,"applied":["zsh"],
 "person":[
  {"component":"apps","needs":"sudo","run":"rigger apply --only apps","note":"its links and seeds did not run"},
  {"component":"tool-config","needs":"secret","keys":["TOOL_TOKEN"],"run":"add TOOL_TOKEN to ~/.config/rigger/secrets.env"},
  {"component":"broken","needs":"failed","error":"…","log":"~/.local/state/…"},
  {"component":"on-apps","needs":"component","on":"apps","run":"rigger apply --only on-apps"}]}
```
- With `--json` the askpass callback refuses and marks the running component, known from the `Started` event; the mark is guarded by a mutex, since askpass serves on its own goroutine. Marked and failed is `sudo`. Marked and done (`sudo x || true`) is `applied` with a note. Failed and unmarked is `failed`. `run` carries `--repo` and `--host` when they were given.
- Needs-secret components go to `Apply` so they emit Skipped and their dependents follow. Under `--json` a failed or slow `op read` (with a timeout) is a per-component `needs: secret`, not a failed plan.
- Unrelated components go on and the push still happens. No terminal-free way to give a password is added.

### status --json
`host`, `platform`, `repo`, `branch` (with `off_default`), `profile`, `profiles`, `host_file` (`add`, `remove`, `exclude_packages`, `include_packages`, `ignore_packages`, `overrides` with key names only), `components`: each `id`, `title`, `group`, `state`, `summary`, `needed_by`, `steps`; `missing_secrets` (names), `pending` (count).

### apply --json
`apply --json [--profile P] [--only a,b] [--dry-run] [--answers …]`. `--dry-run` gives the plan in the same shape as `status`. Without it: `link:` questions in rounds, then the run; `done` or `needs_person` with `applied`, `left`, and `log`. It needs no `--yes`.

### Readable steps
`ComponentStatus.Steps()`, one plain line per unsettled action, built from the probe: `install node@22 (brew/dev.Brewfile)` (every package named, 5 then "and N more"), `run "plugins": zsh/install-plugins.sh` (the cmd's name and `run`, cut to one line, `runs every time` when it has no `check`), `link ~/.zshrc → zsh/.zshrc`, `seed ~/.config/tool/config.toml`, `apt install …`, `set model in claude/settings.json`. Reason in words: `in profile personal, which this machine uses`, `added to this machine in hosts/<host>.yaml`, `needed by <id>`. `status --json`, the JSON questions and the typed prompts use the same text.

### Repo lock
`~/.local/state/rigger/<repo-hash>.lock` with `syscall.Flock`, held for one call, not across rounds. Writers (`sync`, `apply`, `adopt`, the TUI's run) wait up to 10 s, then fail with `busy`. `rigger filter` does not take it: git runs it inside a writer.

### Per-machine keys
```yaml
# hosts/<name>.yaml
overrides:
  claude/settings.json:          # a repo path, JSON only
    model: opus                  # key path: dots between levels, \. for a dot in a name
    effortLevel: high
```
- Validation at session open, next to `mergeHostVars`: the path is clean, inside the repo, ends in `.json` and is tracked; a key path is not empty; the value is YAML that maps to JSON (string, number, bool, null, list, map). A bad entry is an `invalid_overrides` error naming the file and key.
- `internal/jsonkeys`: `Get`, `Set`, `Delete` by key path on raw bytes. It walks the tokens with `encoding/json`'s `Decoder` and `InputOffset` to find the value's byte span and splices only that span, so key order, spaces and the trailing newline stay. A new key goes last in its object, in the object's indentation. No new module.
- Filter: `rigger filter clean <path>` and `rigger filter smudge <path>`, stdin to stdout. `apply` and `sync` register it in the clone's own git config as `filter.rigger.clean = '<os.Executable()> filter clean --host <host> %f'` (smudge likewise, `required` off), rewritten on every run, so a brew upgrade or `--host` heals on the next run. `rigger filter` opens no session: it reads only `hosts/<host>.yaml` and `git show HEAD:<path>`, so a broken manifest cannot break git.
  - clean: for each key this host owns, set HEAD's value, or delete the key when HEAD has none. A file HEAD does not have, or a file that does not parse, passes through unchanged (the gate below catches it).
  - smudge: set the live value that `sync` wrote into the host file (see Live wins).
- Attributes: one line per path *this host* owns (`claude/settings.json filter=rigger`) in a marked block of the clone's `.git/info/attributes`. Nothing is committed, and a machine that owns nothing is untouched.
- Restat: for each path this host owns, `git diff --quiet HEAD -- <path>`; when it exits 0, `git add -- <path>`, which stages a blob equal to HEAD and only refreshes the stat. `sync` runs it before `Changes`, before `Pull` and after an `override` write; `apply` runs it after an `override` write. `Commit` drops a pick that has nothing staged after `add`, so it is never an error. No `git add --renormalize`: it stages the file's other edits too.
- Gate: `Commit` refuses a picked owned path whose staged blob has owned keys that differ from HEAD (a half-written file, or a commit while the filter was missing).
- Accepted risk: a commit made outside rigger while the filter binary is missing carries this machine's value.
- Live wins: an owned key whose live value differs from the host file is a local edit (Claude Code's `/model`). `sync` writes the live value into `hosts/<name>.yaml` before `Pull` and commits it, so smudge writes it back unchanged.
- `apply`: a new action kind `override`; it sets a value only when the live file lacks the key or the file was just linked or cloned, never over a live value (Live wins). It belongs to the component whose link holds the path; validation rejects an override whose path is under no `links` entry (`invalid_overrides`). `Steps()`: `set model in claude/settings.json`.
- Keep or share, in `sync` before the files step: for each changed tracked JSON file, compare its keys with HEAD. A changed key this host does not own is asked when the rule flags it; any other change goes to the files step as today. The rule: the new value holds this machine's home path or host name, another host file owns the key, or the key is a known per-machine key (built in: `model`, `effortLevel`), so the first owner is flagged too. Its default is `keep`. `keep` writes the key and value into the host file, commits it at once with `sy.Commit` (as `DropFromHost` does, sync.go:181-197) and updates the attributes block; `share` is remembered in `~/.config/rigger/state.yaml` (`shared_keys: {path: [key]}`), so the key is not asked again on this machine.
- Text prompt: `claude/settings.json: model is "opus" here, "fable" in the repo (another machine owns this key)`, then `keep it for this machine, or share it? [K/s]`.
- Values in a question pass through the scrub; keys under `env` show no value.

### Tap retry
`Brew.Apply`: before `brew trust --tap`, run `brew tap <name>` for each tap the Brewfile lists and `brew tap` does not list; when it fails with "invalid syntax in tap", run it once more, then go on. `brew bundle` reports anything still wrong.

## What Goes Where
- **Implementation Steps**: rigger code, tests, `internal/skill/SKILL.md`, `README.md`, `docs/setup-repo.md`, `CLAUDE.md`, `docs/plans/20261027-sync-tui.md`, `docs/plans/20261008-background-sync.md`, the backlog files this plan closes.
- **Post-Completion**: a real sync on two machines, driven by an agent; the setup repo's own `overrides`; the release.

## Acceptance Criteria
- Run: `go test -count=1 -short ./tests/`
- `status`, `apply`, `adopt` and `validate` take `--json` and print one record that matches its golden file in `cmd/rigger/testdata/json/`; the `cmd/rigger` JSON tests show it.
- Exit codes are 0 `done`, 1 `error`, 3 `needs_answers` and 4 `needs_person`, and every record after a run names its run log in `log`; the exit-code test in `cmd/rigger/main_test.go` shows it.
- A second writer on the same repo gets a `busy` record under `--json` and a text message without it; `cmd/rigger/main_test.go` shows it.
- Run: `go test -count=1 -run 'TestBrewApplyRetriesTap|TestBrewApplyTapFailsTwice|TestBrewApplySkipsPresentTap' ./internal/action/` (a tap that fails once with "invalid syntax in tap" is tapped again and the bundle step runs)
- `README.md` "Common tasks" shows the two ways a new file reaches every machine, one example each, and a row for keeping a setting different on one machine.
- With no terminal, an agent reaches `done` on a sync with a partial commit and an incoming component using only `--json` and `--answers`; the e2e test shows it, and the stray round's unit test covers strays.
- No record holds a secret value, a password or a credential snippet, including in `summary`, `steps`, `error` and `person`; the JSON tests show it.
- Two machines that own `model` in one JSON file sync in turn with no conflict and keep their own values; the e2e test shows it.
- Run: `go test -count=1 -run TestSkillTeachesJSONLoop ./internal/skill/` (`SKILL.md` teaches `sync --json` with `--answers`, and no longer advises `--yes` or "do not run sync or apply")

## Implementation Steps

### Task 1: Retry a tap that fails on a fresh Mac
**Files:**
- Modify: `internal/action/brew.go`
- Modify: `internal/action/brew_test.go`
- Delete: `docs/backlog/brew-tap-fails-first-run-on-fresh-mac.md`

- [x] `Brew.Apply` taps each missing tap first, with one retry on "invalid syntax in tap" (Tap retry)
- [x] write tests: the unit (tap) cases in Testing Strategy as `TestBrewApplyRetriesTap`, `TestBrewApplyTapFailsTwice` and `TestBrewApplySkipsPresentTap`; `TestBrewApplyTrustsTaps` still passes
- [x] `git rm` the backlog file
- [x] run tests - must pass before task 2

### Task 2: Move sync into internal/syncflow, output unchanged
**Files:**
- Create: `internal/syncflow/syncflow.go`
- Create: `internal/syncflow/dependency.go`
- Create: `internal/syncflow/mocks/dependency_mock.go`
- Create: `internal/syncflow/syncflow_test.go`
- Modify: `cmd/rigger/sync.go`

- [x] `Run(ctx, deps, asker, report)`, `Asker` (`DecideRetired`, `DecideStrays`, `DecideFiles` with commit/skip, `DecideClash`, `DecideIncoming`), `Reporter` (`Step`, `Line`, `Event`)
- [x] `cmd/rigger` keeps the guards and a prompt `Asker`/`Reporter` built from today's helpers; a pure move: output byte for byte the same, today's `sync_test.go` unchanged and passing
- [x] write tests: scripted `Asker` for every path in unit (syncflow)
- [x] run tests - must pass before task 3

### Task 3: Sync flow changes the JSON front end needs
**Files:**
- Modify: `internal/syncflow/syncflow.go`
- Modify: `internal/syncflow/syncflow_test.go`
- Modify: `cmd/rigger/sync.go`
- Modify: `cmd/rigger/sync_test.go`

- [x] the clash check runs before the pull, so `DecideClash` is asked before git touches anything; the prompt text stays, only its place moves
- [x] askpass starts after `DecideIncoming`
- [x] needs-secret components reach `Engine.Apply`, so their dependents are skipped; the text front end prints `--  x skipped: waiting for a secret` and exits 1, as for any skipped component
- [x] write tests: the new order of the clash prompt; a dependent of a missing secret skipped; exit 1 with a missing secret
- [x] run tests - must pass before task 4

### Task 4: Readable steps and reasons
**Files:**
- Modify: `internal/engine/engine.go`
- Modify: `internal/engine/engine_test.go`
- Modify: `internal/app/app.go`
- Modify: `internal/app/app_test.go`
- Modify: `internal/syncflow/syncflow.go`
- Modify: `cmd/rigger/sync.go`
- Modify: `cmd/rigger/sync_test.go`

- [x] `ComponentStatus.Steps()`; `Session.Origin` in words
- [x] the typed prompt prints them under each item instead of the summary column
- [x] write tests: a missing package named, a pending cmd's `run`, a cmd with no `check`, a link, a seed, 6 packages cut; each reason
- [x] run tests - must pass before task 5

### Task 5: The JSON contract
**Files:**
- Create: `internal/jsonout/jsonout.go`
- Create: `internal/jsonout/jsonout_test.go`
- Create: `cmd/rigger/testdata/json/`
- Modify: `cmd/rigger/main.go`
- Modify: `cmd/rigger/main_test.go`
- Modify: `internal/syncer/syncer.go`
- Modify: `internal/syncer/syncer_test.go`

- [x] record type, `v`, states, exit codes, error kinds; the scrub on every string
- [x] `run` pre-scans for `--json`, sends human output away from stdout, writes one record after the command returns, also for flag and usage errors; `--json` with `--yes` refused
- [x] `SIGTERM` joins `NotifyContext`; a cancelled run ends its children and still writes a record
- [x] `LeakError{File, Rule}`, gitleaks through its JSON report
- [x] `validate --json`
- [x] write tests: golden records; one value on stdout on success, failure, a flag error and usage; each state's exit code (0, 1, 3, 4) in `cmd/rigger/main_test.go`; the scrub with a split token; `leak` without a snippet; a cancelled context ends a running child (`sleep`) and still writes an `error` record
- [x] run tests - must pass before task 6

### Task 6: status --json
**Files:**
- Modify: `cmd/rigger/status.go`
- Modify: `cmd/rigger/main_test.go`
- Modify: `internal/app/app.go`
- Modify: `internal/app/app_test.go`

- [x] the record in Technical Details without `overrides` (Task 9 adds it), exit 0 when readable; text output and its exit 1 unchanged
- [x] `op read` with a 10 s timeout; a failed or slow one is a per-component secret need under `--json`
- [x] write tests: golden record; a missing secret by name only; off the default branch; `no_host`; `no_profile`; signed-out `op`
- [x] run tests - must pass before task 7

### Task 7: Repo lock
**Files:**
- Create: `internal/app/lock.go`
- Create: `internal/app/lock_test.go`
- Modify: `cmd/rigger/sync.go`
- Modify: `cmd/rigger/apply.go`
- Modify: `cmd/rigger/adopt.go`
- Modify: `cmd/rigger/tui.go`
- Modify: `cmd/rigger/main_test.go`

- [x] the lock in Technical Details, released by the kernel when the process dies
- [x] `busy` record; a text message for the other front ends
- [x] write tests: a second writer waits and fails; a crashed holder does not block; in `cmd/rigger/main_test.go`, a held lock gives a `busy` record under `--json` and the text message without it
- [x] run tests - must pass before task 8

### Task 8: Raw-byte JSON keys
**Files:**
- Create: `internal/jsonkeys/jsonkeys.go`
- Create: `internal/jsonkeys/jsonkeys_test.go`

- [x] `Get`, `Set`, `Delete` by key path on raw bytes (Per-machine keys)
- [x] write tests: the `jsonkeys` cases in unit (keys)
- [x] run tests - must pass before task 9

### Task 9: Overrides and the filter
**Files:**
- Create: `cmd/rigger/filter.go`
- Create: `cmd/rigger/filter_test.go`
- Modify: `internal/state/state.go`
- Modify: `internal/state/state_test.go`
- Modify: `internal/app/app.go`
- Modify: `internal/app/app_test.go`
- Modify: `internal/syncer/syncer.go`
- Modify: `internal/syncer/syncer_test.go`
- Modify: `cmd/rigger/main.go`
- Modify: `cmd/rigger/sync.go`
- Modify: `cmd/rigger/apply.go`
- Modify: `cmd/rigger/status.go`
- Modify: `cmd/rigger/sync_test.go`
- Modify: `cmd/rigger/main_test.go`
- Modify: `cmd/rigger/testmain_test.go`
- Create: `cmd/rigger/testdata/json/status-overrides.json`

- [x] `HostFile.Overrides` and its validation at session open, including a path under no `links` entry
- [x] `rigger filter clean|smudge --host <host> <path>` without a session; `apply` and `sync` register it with the absolute binary and keep the `.git/info/attributes` block current
- [x] restat of owned paths; `Commit` drops a pick with nothing staged; the gate on owned keys
- [x] `status --json` gains `host_file.overrides` (key names only), with its golden record
- [x] `TestMain` in `cmd/rigger/testmain_test.go` dispatches `filter` when the test binary is called as the filter (an env var it sets), so `os.Executable()` works as the filter command in the git cases
- [x] write tests: the filter cases in unit (keys); validation errors; the git cases in unit (keys); `sync` and `apply` register the filter in the clone's git config and write the `.git/info/attributes` block (`sync_test.go`, `main_test.go`); the `status --json` golden record with `host_file.overrides`
- [x] run tests - must pass before task 10

### Task 10: The override action
**Files:**
- Create: `internal/action/override.go`
- Create: `internal/action/override_test.go`
- Modify: `internal/engine/engine.go`
- Modify: `internal/engine/engine_test.go`
- Modify: `internal/app/app.go`

- [x] the `override` action: probe, apply only where the live file lacks the key or was just linked, restat after a write, `Steps()` line
- [x] write tests: `apply` sets a missing key; a live value that differs is left alone; the restat leaves `git status` clean
- [x] run tests - must pass before task 11

### Task 11: Keep or share a key in sync
**Files:**
- Modify: `internal/syncflow/syncflow.go`
- Modify: `internal/syncflow/syncflow_test.go`
- Modify: `internal/state/state.go`
- Modify: `internal/state/state_test.go`
- Modify: `cmd/rigger/sync.go`
- Modify: `cmd/rigger/sync_test.go`
- Delete: `docs/backlog/per-machine-keys-in-shared-json.md`

- [x] `Asker.DecideKeys`; the rule and its default; `keep` writes and commits the host file and updates the attributes block; `share` goes to `shared_keys`
- [x] Live wins: before `Pull`, a changed owned value goes into the host file and is committed
- [x] the text prompt in Technical Details
- [x] write tests: a home path flags a key; another host's owner flags it; `model` is flagged on the first machine; an unflagged key goes to files; after `keep` the host file is committed and not in the files questions; `share` is not asked again; an owned key changed live goes into the host file and the pull keeps it
- [x] `git rm` the backlog file
- [x] run tests - must pass before task 12

### Task 12: sync --json in rounds
**Files:**
- Create: `cmd/rigger/syncjson.go`
- Create: `cmd/rigger/syncjson_test.go`
- Modify: `cmd/rigger/sync.go`
- Modify: `internal/syncflow/syncflow.go`
- Modify: `internal/syncflow/syncflow_test.go`
- Modify: `internal/syncer/syncer.go`
- Modify: `internal/syncer/syncer_test.go`

- [x] an `Asker` that answers from `--answers` and returns `ErrNeedAnswers` with the step's questions; ids, values and defaults as in Technical Details; content hashes from `git hash-object`
- [x] `--answers` inline or `-`; cumulative; stale ids ignored; `invalid_answers` carries the questions
- [x] layouts export only without `--answers`; a run log for sync; `applied`, `left`, `dropped`, `not_dropped`, `uncommitted`, `pushed`, `ahead`
- [x] guards and sync errors as `error` records; `rebase_in_progress` checked before the branch guard
- [x] write tests: the rounds in Testing Strategy, including `layouts`, `keys` and `clash`; `--no-push`
- [x] run tests - must pass before task 13

### Task 13: needs_person
**Files:**
- Create: `cmd/rigger/person.go`
- Create: `cmd/rigger/person_test.go`
- Modify: `internal/syncflow/syncflow.go`
- Modify: `internal/syncflow/syncflow_test.go`
- Modify: `cmd/rigger/syncjson.go`

- [x] the refusing callback with a guarded mark; failures, sudo, secrets and dependents collected into `person` with the exact command
- [x] the push still happens; exit 4; a push failure keeps `applied` and `person`
- [x] write tests: the person cases in Testing Strategy; values absent from the record
- [x] run tests - must pass before task 14

### Task 14: apply --json and adopt --json
**Files:**
- Modify: `cmd/rigger/apply.go`
- Modify: `cmd/rigger/adopt.go`
- Modify: `internal/app/app.go`
- Modify: `internal/app/app_test.go`
- Modify: `cmd/rigger/main_test.go`
- Create: `cmd/rigger/testdata/json/apply-*.json`, `cmd/rigger/testdata/json/adopt-*.json`

- [x] `apply --json` with `--dry-run`, `--only`, `--profile`, `link:` rounds and `needs_person`
- [x] `adopt --json`: `Session.Adopt` returns a result with the warning as a field; `adopted` per path
- [x] write tests: dry run, a run, a question round, a person step; adopt of a seed and a link
- [x] run tests - must pass before task 15

### Task 15: End to end: the agent's loop and owned keys
**Files:**
- Create: `tests/agent_test.go`
- Create: `tests/overrides_test.go`

- [x] the agent's loop as in Testing Strategy, with stdout and stderr merged in one case
- [x] the owned-key cases of the e2e bullet in Testing Strategy
- [x] run tests - must pass before task 16

### Task 16: Teach the skill and update the docs
**Files:**
- Modify: `internal/skill/SKILL.md`
- Modify: `internal/skill/skill_test.go`
- Modify: `cmd/rigger/main.go`
- Modify: `README.md`
- Modify: `docs/setup-repo.md`
- Modify: `docs/plans/20261027-sync-tui.md`
- Modify: `docs/plans/20261008-background-sync.md`
- Modify: `CLAUDE.md`
- Delete: `docs/backlog/readme-adding-files-flow.md`

- [x] `SKILL.md`: "Running rigger" becomes the loop: `status --json`, `sync --json`, answer, repeat, with the same flags each round; run it when the person asks; picks the request does not cover go to the person; `needs_person` and `error.fix` are shown to them, not run; output that is not one JSON value is a failure; a long call runs in the background with its output in a file; never `--yes`. An `owned_key` question: answer from what the person said, ask when unsure. "New config or package" follows
- [x] usage text in `cmd/rigger/main.go` (with `filter`); `docs/setup-repo.md`: an "Agents" section with the record, states, exit codes and rounds; `overrides` under `hosts/<name>.yaml`, with the accepted risk; `README.md`: one line and a link
- [x] `README.md` "Common tasks": the two ways a new file reaches every machine, one example each (from `docs/backlog/readme-adding-files-flow.md`); a row "keep a setting different on one machine" (`overrides`); the "sort out a sync conflict" row says owned keys never conflict
- [x] `docs/plans/20261027-sync-tui.md`: ships as v0.3.0, `Asker` as here (`DecideFiles` gains discard and ignore there, in the JSON options too), Task 1 and the wording done here, and `grep -nE 'claude\.ai|/home/|/Users/'` on it finds nothing; `docs/plans/20261008-background-sync.md`: the lock is done here
- [x] `CLAUDE.md`: `internal/syncflow`, `internal/jsonout`, `internal/jsonkeys` in Layout; `overrides` in Model; the filter and restat in Gotchas; land order: this plan (v0.2.0), then the sync TUI (v0.3.0)
- [x] write tests: the skill's frontmatter and marker still hold; `TestSkillTeachesJSONLoop` asserts `SKILL.md` contains `sync --json` and `--answers`, and contains neither the string ``Do not run `rigger sync` `` nor ``they need `--yes` `` (both from today's line 41)
- [x] `git rm` the backlog file
- [x] run tests - must pass
- [x] check against the code: every subcommand in `cmd/rigger/main.go` usage is in `docs/setup-repo.md` or `README.md`; every `--json` field named in the "Agents" section exists in a golden record; every path in `CLAUDE.md` Layout exists

## Post-Completion
*Items requiring manual intervention or external systems - no checkboxes, informational only*

- An agent runs a real sync on a machine through the skill: strays, a partial commit, an incoming component; check the picks and the commit it made.
- The setup repo: add `overrides` for `claude/settings.json` (`model`, `effortLevel`) on each machine, then sync each in turn and check that the file no longer conflicts.
- On a fresh Mac (the VM matrix), the first apply with a third-party tap passes.
- Refresh epic #37's task list to this plan's 16 tasks.
- The PR body closes #60, #64 and #65; move this plan to `docs/plans/completed/` before the landing push.
- Release v0.2.0 (tag after master CI is green); upgrade on each machine and rerun `rigger skill install`, which replaces the marked file.
