---
worth: yes
where: cmd/rigger/main.go:196
added: 2026-12-27
---
# `--json` errors lose their kind and give a placeholder fix

An agent reads `error.kind` to decide what to tell the person. `jsonError` never returns `off_default_branch` or `invalid_overrides`: both come out as `other`. A `conflict` gives `git -C <repo> pull --rebase` as its fix, a placeholder, while the text output prints the real commands (`conflictFix` in `cmd/rigger/sync.go`).

Wanted: typed errors for both kinds, and the commands of `conflictFix` in `error.fix`.
