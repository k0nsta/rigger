package syncflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrNeedAnswers stops a sync round at its first unanswered question.
var ErrNeedAnswers = errors.New("sync needs answers")

// AnswerStopper is implemented by round based askers. Run checks it after each question step.
type AnswerStopper interface{ AnswerError() error }

// PersonRequired signals that sync completed its push but needs human follow-up.
type PersonRequired struct{}

func (PersonRequired) Error() string { return "sync needs a person" }

func answerError(a Asker) error {
	if s, ok := a.(AnswerStopper); ok {
		return s.AnswerError()
	}
	return nil
}

// Run commits selected local changes, pulls and applies the repo, then pushes.
func Run(ctx context.Context, deps Dependency, asker Asker, report Reporter) error {
	retired := deps.ExportLayouts(ctx)
	if err := deps.DropRetired(ctx, retired, asker); err != nil {
		return err
	}
	if err := answerError(asker); err != nil {
		return err
	}
	if err := deps.HandleStrays(ctx, asker); err != nil {
		return err
	}
	if err := answerError(asker); err != nil {
		return err
	}

	changes, err := deps.Changes(ctx)
	if err != nil {
		return err
	}
	warnings, err := deps.Warnings(ctx, changes)
	if err != nil {
		return err
	}
	for _, warning := range warnings {
		report.Line("warning: " + warning)
	}
	questions, err := deps.KeyQuestions(ctx, changes)
	if err != nil {
		return err
	}
	decisions := asker.DecideKeys(questions)
	if err := answerError(asker); err != nil {
		return err
	}
	keptKey := false
	for _, decision := range decisions {
		var q KeyQuestion
		for _, candidate := range questions {
			if candidate.Path == decision.Path && candidate.Key == decision.Key {
				q = candidate
				break
			}
		}
		if q.Path == "" {
			continue
		}
		if decision.Keep {
			err = deps.KeepKey(ctx, q)
			keptKey = true
		} else {
			err = deps.ShareKey(ctx, q)
		}
		if err != nil {
			return err
		}
	}
	if err := answerError(asker); err != nil {
		return err
	}
	if keptKey {
		changes, err = deps.Changes(ctx)
		if err != nil {
			return err
		}
	}
	files, skipped := asker.DecideFiles(changes)
	if recorder, ok := deps.(interface{ RecordUncommitted([]string) }); ok {
		recorder.RecordUncommitted(skipped)
	}
	if err := answerError(asker); err != nil {
		return err
	}
	committed, err := deps.Commit(ctx, files)
	if err != nil {
		return err
	}
	if len(committed) > 0 {
		report.Line(fmt.Sprintf("committed %d file(s)", len(committed)))
	}
	if gone := len(files) - len(committed); gone > 0 {
		report.Line(fmt.Sprintf("%d picked file(s) have no change any more (committed meanwhile, maybe by another session): nothing to commit for them", gone))
	}
	if err := answerError(asker); err != nil {
		return err
	}
	clashErr := deps.CheckClash(ctx, asker)
	if err := answerError(asker); err != nil {
		return err
	}
	if clashErr != nil {
		return clashErr
	}

	report.Step("pulling…")
	if err := deps.Pull(ctx, asker); err != nil {
		return err
	}
	failed, skipped, err := deps.ApplyIncoming(ctx, asker, report)
	if answerErr := answerError(asker); answerErr != nil {
		return answerErr
	}
	if err != nil {
		return err
	}
	if deps.NoPush() {
		report.Line("not pushed (--no-push)")
		if p, ok := deps.(interface{ PersonItems() []PersonItem }); ok && len(p.PersonItems()) > 0 {
			return PersonRequired{}
		}
		return NotFinished(failed, skipped)
	}
	if deps.Ahead(ctx) > 0 {
		report.Step("pushing…")
		if err := deps.Push(ctx); err != nil {
			if notFinished := NotFinished(failed, skipped); notFinished != nil {
				return fmt.Errorf("%w; %v", err, notFinished)
			}
			return err
		}
	}
	if p, ok := deps.(interface{ PersonItems() []PersonItem }); ok && len(p.PersonItems()) > 0 {
		return PersonRequired{}
	}
	if err := NotFinished(failed, skipped); err != nil {
		return err
	}
	report.Line("in sync")
	return nil
}

// NotFinished reports components that failed or were skipped during apply.
func NotFinished(failed, skipped []string) error {
	if len(failed)+len(skipped) == 0 {
		return nil
	}
	return fmt.Errorf("not finished: failed [%s], skipped [%s]", strings.Join(failed, ", "), strings.Join(skipped, ", "))
}
