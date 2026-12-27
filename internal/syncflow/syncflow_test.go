package syncflow_test

import (
	"context"
	"errors"
	"testing"

	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
	"github.com/k0nsta/rigger/internal/syncflow/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type scriptedAsker struct {
	files    []string
	skip     []string
	incoming []engine.ComponentStatus
	clash    bool
	order    *[]string
}

func (a *scriptedAsker) DecideRetired(syncflow.Retired, []syncer.Change) bool { return true }
func (a *scriptedAsker) DecideStrays(string, int) (string, bool, bool)        { return "", false, true }
func (a *scriptedAsker) DecideFiles(changes []syncer.Change) ([]string, []string) {
	return a.files, a.skip
}
func (a *scriptedAsker) DecideKeys([]syncflow.KeyQuestion) []syncflow.KeyDecision { return nil }
func (a *scriptedAsker) DecideClash(files []string) []string {
	if a.order != nil {
		*a.order = append(*a.order, "clash prompt")
	}
	if a.clash {
		return files
	}
	return nil
}
func (a *scriptedAsker) DecideIncoming(p []engine.ComponentStatus) ([]engine.ComponentStatus, []int) {
	return a.incoming, nil
}

type reporter struct {
	lines, steps []string
	events       []engine.Event
}

func (r *reporter) Step(s string)        { r.steps = append(r.steps, s) }
func (r *reporter) Line(s string)        { r.lines = append(r.lines, s) }
func (r *reporter) Event(e engine.Event) { r.events = append(r.events, e) }

func TestRunSuccessAndNoPush(t *testing.T) {
	for _, noPush := range []bool{false, true} {
		t.Run(map[bool]string{false: "push", true: "no-push"}[noPush], func(t *testing.T) {
			var committed []string
			deps := &mocks.Dependency{NoPushValue: noPush, AheadValue: 1,
				ChangesFunc:  func(context.Context) ([]syncer.Change, error) { return []syncer.Change{{Path: "manifest.yaml"}}, nil },
				WarningsFunc: func(context.Context, []syncer.Change) ([]string, error) { return []string{"watch your path"}, nil },
				CommitFunc: func(_ context.Context, files []string) ([]string, error) {
					committed = append(committed, files...)
					return files, nil
				},
			}
			ask := &scriptedAsker{files: []string{"manifest.yaml"}}
			rep := &reporter{}
			err := syncflow.Run(context.Background(), deps, ask, rep)
			if noPush {
				require.NoError(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, []string{"pulling…", "pushing…"}, rep.steps)
			}
			assert.Equal(t, []string{"manifest.yaml"}, committed)
			assert.Contains(t, rep.lines, "warning: watch your path")
			if noPush {
				assert.Contains(t, rep.lines, "not pushed (--no-push)")
			} else {
				assert.Contains(t, rep.lines, "in sync")
			}
		})
	}
}

func TestRunStopsAtEachFailedStage(t *testing.T) {
	failure := errors.New("failed")
	for _, stage := range []string{"retired", "strays", "changes", "warnings", "commit", "clash", "pull", "apply", "push"} {
		t.Run(stage, func(t *testing.T) {
			deps := &mocks.Dependency{AheadValue: 1}
			fail := func() error { return failure }
			switch stage {
			case "retired":
				deps.DropRetiredFunc = func(context.Context, []syncflow.Retired, syncflow.Asker) error { return fail() }
			case "strays":
				deps.HandleStraysFunc = func(context.Context, syncflow.Asker) error { return fail() }
			case "changes":
				deps.ChangesFunc = func(context.Context) ([]syncer.Change, error) { return nil, fail() }
			case "warnings":
				deps.WarningsFunc = func(context.Context, []syncer.Change) ([]string, error) { return nil, fail() }
			case "commit":
				deps.CommitFunc = func(context.Context, []string) ([]string, error) { return nil, fail() }
			case "pull":
				deps.PullFunc = func(context.Context, syncflow.Asker) error { return fail() }
			case "clash":
				deps.CheckClashFunc = func(context.Context, syncflow.Asker) error { return fail() }
			case "apply":
				deps.ApplyIncomingFunc = func(context.Context, syncflow.Asker, syncflow.Reporter) ([]string, []string, error) {
					return nil, nil, fail()
				}
			case "push":
				deps.PushFunc = func(context.Context) error { return fail() }
			}
			err := syncflow.Run(context.Background(), deps, &scriptedAsker{}, &reporter{})
			require.ErrorIs(t, err, failure)
		})
	}
}

func TestRunChecksClashBeforePull(t *testing.T) {
	var order []string
	deps := &mocks.Dependency{
		CheckClashFunc: func(_ context.Context, asker syncflow.Asker) error {
			order = append(order, "check clash")
			asker.DecideClash([]string{"file"})
			return nil
		},
		PullFunc: func(context.Context, syncflow.Asker) error {
			order = append(order, "pull")
			return nil
		},
	}
	require.NoError(t, syncflow.Run(context.Background(), deps, &scriptedAsker{clash: true, order: &order}, &reporter{}))
	assert.Equal(t, []string{"check clash", "clash prompt", "pull"}, order)
}

type recordingDependency struct {
	*mocks.Dependency
	uncommitted []string
}

func (d *recordingDependency) RecordUncommitted(files []string) {
	d.uncommitted = append(d.uncommitted, files...)
}

func TestRunRecordsSkippedFilesAsUncommitted(t *testing.T) {
	deps := &recordingDependency{Dependency: &mocks.Dependency{
		ChangesFunc: func(context.Context) ([]syncer.Change, error) {
			return []syncer.Change{{Path: "keep"}, {Path: "skip"}}, nil
		},
	}}
	asker := &scriptedAsker{files: []string{"keep"}, skip: []string{"skip"}}
	require.NoError(t, syncflow.Run(context.Background(), deps, asker, &reporter{}))
	assert.Equal(t, []string{"skip"}, deps.uncommitted)
}

type clashStoppedAsker struct{ scriptedAsker }

func (clashStoppedAsker) AnswerError() error { return syncflow.ErrNeedAnswers }

func TestRunReturnsClashAnswerRequestBeforeClashError(t *testing.T) {
	deps := &mocks.Dependency{CheckClashFunc: func(_ context.Context, asker syncflow.Asker) error {
		asker.DecideClash([]string{"file"})
		return errors.New("default keep stopped the sync")
	}}
	err := syncflow.Run(context.Background(), deps, &clashStoppedAsker{}, &reporter{})
	require.ErrorIs(t, err, syncflow.ErrNeedAnswers)
}

func TestRunReportsUnfinishedApply(t *testing.T) {
	deps := &mocks.Dependency{NoPushValue: true, ApplyIncomingFunc: func(context.Context, syncflow.Asker, syncflow.Reporter) ([]string, []string, error) {
		return []string{"editor"}, []string{"shell"}, nil
	}}
	err := syncflow.Run(context.Background(), deps, &scriptedAsker{}, &reporter{})
	require.ErrorContains(t, err, "not finished: failed [editor], skipped [shell]")
}

type personDependency struct {
	*mocks.Dependency
	items []syncflow.PersonItem
}

func (d *personDependency) PersonItems() []syncflow.PersonItem { return d.items }

func TestRunPushesThenRequestsPerson(t *testing.T) {
	pushed := false
	deps := &personDependency{
		Dependency: &mocks.Dependency{AheadValue: 1, ApplyIncomingFunc: func(context.Context, syncflow.Asker, syncflow.Reporter) ([]string, []string, error) {
			return []string{"apps"}, []string{"dependent"}, nil
		}},
		items: []syncflow.PersonItem{{Component: "apps", Needs: "sudo"}},
	}
	deps.PushFunc = func(context.Context) error { pushed = true; return nil }
	err := syncflow.Run(context.Background(), deps, &scriptedAsker{}, &reporter{})
	var needs syncflow.PersonRequired
	require.ErrorAs(t, err, &needs)
	assert.True(t, pushed)
}

func TestRunNoPushRequestsPersonBeforeUnfinished(t *testing.T) {
	deps := &personDependency{
		Dependency: &mocks.Dependency{NoPushValue: true, ApplyIncomingFunc: func(context.Context, syncflow.Asker, syncflow.Reporter) ([]string, []string, error) {
			return []string{"apps"}, []string{"dependent"}, nil
		}},
		items: []syncflow.PersonItem{{Component: "apps", Needs: "failed"}},
	}
	err := syncflow.Run(context.Background(), deps, &scriptedAsker{}, &reporter{})
	var needs syncflow.PersonRequired
	require.ErrorAs(t, err, &needs)
}

func TestRunPushFailurePreservesPersonOutcome(t *testing.T) {
	items := []syncflow.PersonItem{{Component: "apps", Needs: "sudo"}}
	deps := &personDependency{
		Dependency: &mocks.Dependency{AheadValue: 1, ApplyIncomingFunc: func(context.Context, syncflow.Asker, syncflow.Reporter) ([]string, []string, error) {
			return []string{"apps"}, nil, nil
		}, PushFunc: func(context.Context) error { return errors.New("push failed") }},
		items: items,
	}
	err := syncflow.Run(context.Background(), deps, &scriptedAsker{}, &reporter{})
	require.ErrorContains(t, err, "push failed")
	assert.Equal(t, items, deps.PersonItems())
}

type stoppedAsker struct{ scriptedAsker }

func (stoppedAsker) AnswerError() error { return syncflow.ErrNeedAnswers }

func TestRunStopsBeforeNextStepWhenAnswersAreNeeded(t *testing.T) {
	straysCalled := false
	deps := &mocks.Dependency{HandleStraysFunc: func(context.Context, syncflow.Asker) error { straysCalled = true; return nil }}
	err := syncflow.Run(context.Background(), deps, &stoppedAsker{}, &reporter{})
	require.ErrorIs(t, err, syncflow.ErrNeedAnswers)
	assert.False(t, straysCalled)
}
