// Package mocks contains small scripted syncflow dependencies for tests.
package mocks

import (
	"context"

	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
)

// Dependency is a function-backed implementation of syncflow.Dependency.
type Dependency struct {
	ExportLayoutsFunc func(context.Context) []syncflow.Retired
	DropRetiredFunc   func(context.Context, []syncflow.Retired, syncflow.Asker) error
	HandleStraysFunc  func(context.Context, syncflow.Asker) error
	ChangesFunc       func(context.Context) ([]syncer.Change, error)
	WarningsFunc      func(context.Context, []syncer.Change) ([]string, error)
	KeyQuestionsFunc  func(context.Context, []syncer.Change) ([]syncflow.KeyQuestion, error)
	KeepKeyFunc       func(context.Context, syncflow.KeyQuestion) error
	ShareKeyFunc      func(context.Context, syncflow.KeyQuestion) error
	CommitFunc        func(context.Context, []string) ([]string, error)
	CheckClashFunc    func(context.Context, syncflow.Asker) error
	PullFunc          func(context.Context, syncflow.Asker) error
	ApplyIncomingFunc func(context.Context, syncflow.Asker, syncflow.Reporter) ([]string, []string, error)
	NoPushValue       bool
	AheadValue        int
	PushFunc          func(context.Context) error
}

func (d *Dependency) KeyQuestions(ctx context.Context, c []syncer.Change) ([]syncflow.KeyQuestion, error) {
	if d.KeyQuestionsFunc != nil {
		return d.KeyQuestionsFunc(ctx, c)
	}
	return nil, nil
}
func (d *Dependency) KeepKey(ctx context.Context, q syncflow.KeyQuestion) error {
	if d.KeepKeyFunc != nil {
		return d.KeepKeyFunc(ctx, q)
	}
	return nil
}
func (d *Dependency) ShareKey(ctx context.Context, q syncflow.KeyQuestion) error {
	if d.ShareKeyFunc != nil {
		return d.ShareKeyFunc(ctx, q)
	}
	return nil
}

func (d *Dependency) ExportLayouts(ctx context.Context) []syncflow.Retired {
	if d.ExportLayoutsFunc != nil {
		return d.ExportLayoutsFunc(ctx)
	}
	return nil
}
func (d *Dependency) DropRetired(ctx context.Context, r []syncflow.Retired, a syncflow.Asker) error {
	if d.DropRetiredFunc != nil {
		return d.DropRetiredFunc(ctx, r, a)
	}
	return nil
}
func (d *Dependency) HandleStrays(ctx context.Context, a syncflow.Asker) error {
	if d.HandleStraysFunc != nil {
		return d.HandleStraysFunc(ctx, a)
	}
	return nil
}
func (d *Dependency) Changes(ctx context.Context) ([]syncer.Change, error) {
	if d.ChangesFunc != nil {
		return d.ChangesFunc(ctx)
	}
	return nil, nil
}
func (d *Dependency) Warnings(ctx context.Context, c []syncer.Change) ([]string, error) {
	if d.WarningsFunc != nil {
		return d.WarningsFunc(ctx, c)
	}
	return nil, nil
}
func (d *Dependency) Commit(ctx context.Context, f []string) ([]string, error) {
	if d.CommitFunc != nil {
		return d.CommitFunc(ctx, f)
	}
	return nil, nil
}
func (d *Dependency) CheckClash(ctx context.Context, a syncflow.Asker) error {
	if d.CheckClashFunc != nil {
		return d.CheckClashFunc(ctx, a)
	}
	return nil
}
func (d *Dependency) Pull(ctx context.Context, a syncflow.Asker) error {
	if d.PullFunc != nil {
		return d.PullFunc(ctx, a)
	}
	return nil
}
func (d *Dependency) ApplyIncoming(ctx context.Context, a syncflow.Asker, r syncflow.Reporter) ([]string, []string, error) {
	if d.ApplyIncomingFunc != nil {
		return d.ApplyIncomingFunc(ctx, a, r)
	}
	return nil, nil, nil
}
func (d *Dependency) NoPush() bool              { return d.NoPushValue }
func (d *Dependency) Ahead(context.Context) int { return d.AheadValue }
func (d *Dependency) Push(ctx context.Context) error {
	if d.PushFunc != nil {
		return d.PushFunc(ctx)
	}
	return nil
}
