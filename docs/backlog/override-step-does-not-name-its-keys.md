---
worth: yes
where: internal/engine/engine.go:143
added: 2026-12-27
---
# the override step does not say which keys it sets

The plan shows `set missing keys in <file>` for `overrides`. The person cannot see what changes.

Wanted: `set model in claude/settings.json`: the key names and the repo path, never the values.
