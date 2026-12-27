package syncflow

import (
	"context"

	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/syncer"
)

// Asker supplies the decisions sync needs from a person (or an automated caller).
type Asker interface {
	DecideRetired(retired Retired, files []syncer.Change) bool
	DecideStrays(prompt string, brewfiles int) (answer string, all, ok bool)
	DecideFiles([]syncer.Change) (commit, skip []string)
	DecideKeys([]KeyQuestion) []KeyDecision
	DecideClash(files []string) (discard []string)
	DecideIncoming([]engine.ComponentStatus) (apply []engine.ComponentStatus, drop []int)
}

// KeyQuestion describes an unowned JSON value that may be machine-specific.
type KeyQuestion struct{ Path, Key, Value, RepoValue, Reason string }

// KeyDecision records whether a candidate should stay private or become shared.
type KeyDecision struct {
	Path, Key string
	Keep      bool
}

// Reporter receives progress and apply events from a sync.
type Reporter interface {
	Step(string)
	Line(string)
	Event(engine.Event)
}

// Dependency is the environment-specific work performed by a sync.
type Dependency interface {
	ExportLayouts(context.Context) []Retired
	DropRetired(context.Context, []Retired, Asker) error
	HandleStrays(context.Context, Asker) error
	Changes(context.Context) ([]syncer.Change, error)
	Warnings(context.Context, []syncer.Change) ([]string, error)
	KeyQuestions(context.Context, []syncer.Change) ([]KeyQuestion, error)
	KeepKey(context.Context, KeyQuestion) error
	ShareKey(context.Context, KeyQuestion) error
	Commit(context.Context, []string) ([]string, error)
	CheckClash(context.Context, Asker) error
	Pull(context.Context, Asker) error
	ApplyIncoming(context.Context, Asker, Reporter) (failed, skipped []string, err error)
	NoPush() bool
	Ahead(context.Context) int
	Push(context.Context) error
}

// Retired is a layouts snapshot the remote no longer tracks.
type Retired struct {
	Name string
	Dir  string
}

// PersonItem describes one component that needs follow-up after sync.
type PersonItem struct {
	Component string   `json:"component"`
	Needs     string   `json:"needs"`
	Keys      []string `json:"keys,omitempty"`
	Error     string   `json:"error,omitempty"`
	Note      string   `json:"note,omitempty"`
	On        string   `json:"on,omitempty"`
	Run       string   `json:"run,omitempty"`
}
