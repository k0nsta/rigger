---
worth: yes
where: cmd/rigger/apply.go:91
added: 2026-12-27
---
# `apply --json --dry-run` prints the whole table to stderr and names no log

Under `--json`, human output goes to stderr (`cmd/rigger/main.go:150`), so a dry run prints its full status table there: one line per component plus the header. The plan allows at most one line per step on stderr, and the record has no `log`.

Wanted: the dry run writes its table to a run log, names it in `log`, and keeps stderr to a line per step at most.
