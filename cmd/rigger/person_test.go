package main

import (
	"encoding/json"
	"testing"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/jsonout"
	"github.com/k0nsta/rigger/internal/manifest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectPersonCases(t *testing.T) {
	statuses := []engine.ComponentStatus{
		{Component: &manifest.Component{ID: "sudo-app"}},
		{Component: &manifest.Component{ID: "sudo-ok"}},
		{Component: &manifest.Component{ID: "broken"}},
		{Component: &manifest.Component{ID: "after-broken", Requires: []string{"broken"}}},
		{Component: &manifest.Component{ID: "with-secret", Seeds: []manifest.Seed{{Secrets: []string{"TOOL_TOKEN"}}}}, State: action.NeedsSecret},
		{Component: &manifest.Component{ID: "after-secret", Requires: []string{"with-secret"}}},
	}
	tracker := &personTracker{flags: sessionFlags{repo: "/setup", host: "laptop"}}
	tracker.event(engine.Event{Component: "sudo-app", Kind: engine.Started})
	tracker.refuse()
	tracker.event(engine.Event{Component: "sudo-ok", Kind: engine.Started})
	tracker.refuse()
	outcomes := []engine.Outcome{
		{Component: "sudo-app", Kind: engine.Failed, Err: assert.AnError},
		{Component: "sudo-ok", Kind: engine.Done},
		{Component: "broken", Kind: engine.Failed, Err: assert.AnError},
		{Component: "after-broken", Kind: engine.Skipped},
		{Component: "with-secret", Kind: engine.Skipped},
		{Component: "after-secret", Kind: engine.Skipped},
	}
	person := collectPerson(statuses, outcomes, tracker)
	require.Len(t, person, 6)
	assert.Equal(t, "sudo", person[0].Needs)
	assert.Equal(t, "rigger apply --only sudo-app --repo /setup --host laptop", person[0].Run)
	assert.Equal(t, "applied", person[1].Needs)
	assert.NotEmpty(t, person[1].Note)
	assert.Equal(t, "failed", person[2].Needs)
	assert.Equal(t, "component", person[3].Needs)
	assert.Equal(t, "broken", person[3].On)
	assert.Equal(t, "secret", person[4].Needs)
	assert.Equal(t, []string{"TOOL_TOKEN"}, person[4].Keys)
	assert.Equal(t, "secret", person[5].Needs)
	assert.Equal(t, "with-secret", person[5].On)
	assert.Equal(t, []string{"TOOL_TOKEN"}, person[5].Keys)

	b, err := json.Marshal(jsonout.Record{Version: jsonout.Version, Command: "sync", State: jsonout.NeedsPerson, Data: map[string]any{"person": person}})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "password")
	assert.NotContains(t, string(b), "secret-value")
	assert.Contains(t, string(b), "TOOL_TOKEN")
}

func TestCollectPersonFailedWithoutRefusal(t *testing.T) {
	cs := engine.ComponentStatus{Component: &manifest.Component{ID: "broken"}}
	person := collectPerson([]engine.ComponentStatus{cs}, []engine.Outcome{{Component: "broken", Kind: engine.Failed, Err: assert.AnError}}, &personTracker{})
	require.Len(t, person, 1)
	assert.Equal(t, "failed", person[0].Needs)
}

func TestCollectPersonSkippedForAnotherReason(t *testing.T) {
	cs := engine.ComponentStatus{Component: &manifest.Component{ID: "app", Requires: []string{"lib"}}}
	person := collectPerson([]engine.ComponentStatus{cs}, []engine.Outcome{{Component: "app", Kind: engine.Skipped, Err: assert.AnError}}, &personTracker{})
	require.Len(t, person, 1)
	assert.Equal(t, "failed", person[0].Needs)
	assert.Equal(t, assert.AnError.Error(), person[0].Error)
}

func TestSudoPasswordNeverPromptsUnderJSON(t *testing.T) {
	c, out := newCLI(t, true)
	c.jsonMode = true
	tracker := &personTracker{}
	tracker.event(engine.Event{Component: "needs-sudo", Kind: engine.Started})
	password, ok := c.sudoPassword(tracker)("Password")
	assert.Empty(t, password)
	assert.False(t, ok)
	assert.True(t, tracker.wasRefused("needs-sudo"))
	assert.Empty(t, out.String(), "no prompt even on a terminal")
}

func TestJSONAskpassRefusesAndMarksCurrentComponent(t *testing.T) {
	tracker := &personTracker{}
	tracker.event(engine.Event{Component: "needs-sudo", Kind: engine.Started})
	password, ok := tracker.refusePassword("Password:")
	assert.Empty(t, password)
	assert.False(t, ok)
	assert.True(t, tracker.wasRefused("needs-sudo"))
}
