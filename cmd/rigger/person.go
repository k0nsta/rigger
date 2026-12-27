package main

import (
	"sync"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/syncflow"
)

// personTracker associates an askpass refusal with the component running when
// sudo requested its password. Askpass runs on its own goroutine.
type personTracker struct {
	mu      sync.Mutex
	current string
	refused map[string]bool
	flags   sessionFlags
	items   []syncflow.PersonItem
	applied []string
}

func (p *personTracker) event(ev engine.Event) {
	if ev.Kind == engine.Started {
		p.mu.Lock()
		p.current = ev.Component
		p.mu.Unlock()
	}
}

func (p *personTracker) refuse() {
	p.mu.Lock()
	if p.refused == nil {
		p.refused = map[string]bool{}
	}
	if p.current != "" {
		p.refused[p.current] = true
	}
	p.mu.Unlock()
}

// refusePassword is used by JSON sync, where askpass must not prompt on a
// terminal because the caller expects a machine-readable result.
func (p *personTracker) refusePassword(string) (string, bool) {
	p.refuse()
	return "", false
}

func (p *personTracker) wasRefused(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refused[id]
}

func collectPerson(statuses []engine.ComponentStatus, outcomes []engine.Outcome, tracker *personTracker) []syncflow.PersonItem {
	outByID := make(map[string]engine.Outcome, len(outcomes))
	statusByID := make(map[string]engine.ComponentStatus, len(statuses))
	for _, outcome := range outcomes {
		outByID[outcome.Component] = outcome
	}
	for _, cs := range statuses {
		statusByID[cs.ID()] = cs
	}
	var person []syncflow.PersonItem
	for _, cs := range statuses {
		id := cs.ID()
		outcome, hasOutcome := outByID[id]
		if !hasOutcome {
			continue
		}
		if tracker.wasRefused(id) && outcome.Kind == engine.Done {
			person = append(person, syncflow.PersonItem{Component: id, Needs: "applied", Note: "sudo was refused; the command handled it", Run: syncApplyCommand(id, tracker.flags)})
			continue
		}
		if cs.State == action.NeedsSecret {
			// Engine action states use a typed value; MissingSecrets gives the
			// names without exposing their values.
			person = append(person, syncflow.PersonItem{Component: id, Needs: "secret", Keys: componentSecretNames(cs), Run: syncApplyCommand(id, tracker.flags)})
			continue
		}
		if outcome.Kind == engine.Failed {
			needs := "failed"
			if tracker.wasRefused(id) {
				needs = "sudo"
			}
			item := syncflow.PersonItem{Component: id, Needs: needs, Run: syncApplyCommand(id, tracker.flags)}
			if outcome.Err != nil {
				item.Error = outcome.Err.Error()
			}
			person = append(person, item)
			continue
		}
		if outcome.Kind == engine.Skipped {
			// a skip with no known cause still needs a person: exit 0 or a bare error would hide it
			item := syncflow.PersonItem{Component: id, Needs: "failed", Run: syncApplyCommand(id, tracker.flags)}
			if outcome.Err != nil {
				item.Error = outcome.Err.Error()
			}
			for _, required := range cs.Component.Requires {
				if failed, ok := outByID[required]; ok && (failed.Kind == engine.Failed || failed.Kind == engine.Skipped) {
					needs := "component"
					if statusByID[required].State == action.NeedsSecret {
						needs = "secret"
					}
					item = syncflow.PersonItem{Component: id, Needs: needs, On: required, Run: syncApplyCommand(id, tracker.flags)}
					if needs == "secret" {
						item.Keys = componentSecretNames(statusByID[required])
					}
					break
				}
			}
			person = append(person, item)
		}
	}
	return person
}

func componentSecretNames(cs engine.ComponentStatus) []string {
	var keys []string
	for _, seed := range cs.Component.Seeds {
		keys = append(keys, seed.Secrets...)
	}
	for _, cmd := range cs.Component.Cmds {
		keys = append(keys, cmd.Secrets...)
	}
	return keys
}
