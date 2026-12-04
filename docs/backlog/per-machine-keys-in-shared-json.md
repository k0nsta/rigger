---
worth: yes
where: internal/syncer/syncer.go:382
added: 2026-12-04
---
# per-machine keys in a shared JSON file make every sync conflict

`claude/settings.json` is rewritten by Claude Code on each machine (`model`, `effortLevel`, plugin paths),
so `sync` commits each machine's values back and the next pull hits `ErrConflict` (setup repo: the last
10 commits on that file come from three machines, e.g. `3b994d7` `model: fable → opus`). Wanted: a host
file names the keys it owns and their values:

```yaml
# hosts/<name>.yaml
overrides:
  claude/settings.json: {model: opus, effortLevel: high}
```

The repo copy keeps the shared value; the machine sees its own.

- **Mechanism.** `~/.claude` is one directory link, so the live file is the repo file and rigger cannot
  render a separate copy. A git clean/smudge filter fits: clean puts HEAD's value back for owned keys
  before staging, so they never show as changes or conflicts; smudge and `apply` write the host values.
  rigger sets `filter.rigger.*` in the clone's local git config on apply. Keep key order and formatting:
  clean edits values in the raw bytes, so its output is byte-identical to HEAD when only owned keys differ.
- **A changed key that is not owned yet.** `sync` asks "keep for this machine / share". The default comes
  from a rule, no AI: the value holds a home path or this host's name, or the key is a known per-machine
  key (`model`, `effortLevel`) → keep; anything else → share. The answer goes to the host file, so each
  key is asked once.
- **AI decides through the agent, not inside rigger.** In `sync --json` (0.2.0) this is one more question
  type; the agent that drives rigger answers it with full context. No model call or API key in rigger: the
  file can hold tokens (`env`), host names and home paths, and rigger is public.
- Open: filter vs. rigger rewriting the staged blob itself during `sync` (no git config, but
  `pull --rebase` then sees a dirty tree); `git add --renormalize` after a host file edit.
