---
worth: yes
where: cmd/rigger/sync.go:322
added: 2026-12-27
---
# a short host name flags unrelated JSON values as per-machine

`KeyQuestions` asks to keep a changed key for this machine when its value contains the host name, as a plain substring. On a host named `box`, the value `sandbox` is flagged.

Wanted: match the host name as a whole word.
