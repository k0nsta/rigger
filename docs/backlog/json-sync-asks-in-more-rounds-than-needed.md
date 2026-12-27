---
worth: yes
where: cmd/rigger/syncjson.go
added: 2026-12-27
---
# `sync --json` asks in more rounds than it needs, and component questions say too little

- Stray packages come one per round, not all of them together. With 85 strays that is 85 calls.
- Questions about replaced links come one round after the component questions of the same step.
- A component question has no `why`, and applying a component does not bring its pending prerequisite along, as the typed prompt does.

Wanted: one round per step, with the reason and the prerequisite.
