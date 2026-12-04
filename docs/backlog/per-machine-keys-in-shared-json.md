---
worth: yes
where: internal/syncer/syncer.go:382
added: 2026-12-04
---
# per-machine keys in a shared JSON file make every sync conflict

`claude/settings.json` is rewritten by Claude Code on each machine (`model`, `effortLevel`, plugin paths),
so `sync` commits each machine's values back and the next pull hits `ErrConflict` (setup repo: 10 of the
last commits on that file come from three machines, e.g. `3b994d7` `model: fable → opus`). Wanted: a host
file names the keys it owns and their values, e.g.

```yaml
# hosts/<name>.yaml
overrides:
  claude/settings.json: {model: opus, effortLevel: high}
```

The repo copy keeps the shared value; the machine sees its own. Constraint: `~/.claude` is one directory
link, so the live file is the repo file and rigger cannot render a separate copy. A git clean/smudge filter
(`.gitattributes` + `rigger filter`) fits that: clean puts the committed value back for owned keys before
staging, so they never show as changes or conflicts; smudge/apply writes the host values. Open: how a
changed owned key reaches the host file (sync could offer "keep for this machine / share"), and keeping key
order and formatting stable so the clean output is byte-identical.
