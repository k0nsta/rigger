package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
)

type syncJSONAsker struct {
	answers    map[string]string
	questions  []map[string]any
	err        error
	ctx        context.Context
	runner     syncer.Runner
	repo       string
	dropped    []string
	notDropped []string
}

func (a *syncJSONAsker) RecordDrop(id string, dropped bool) {
	if dropped {
		a.dropped = append(a.dropped, id)
	} else {
		a.notDropped = append(a.notDropped, id)
	}
}

type syncNeedAnswers struct {
	Step      string
	Questions []map[string]any
	Invalid   bool
}

func (e *syncNeedAnswers) Error() string {
	if e.Invalid {
		return "invalid answer value"
	}
	return "answers required"
}
func (e *syncNeedAnswers) Unwrap() error { return syncflow.ErrNeedAnswers }
func (a *syncJSONAsker) AnswerError() error {
	if a.err != nil {
		return &syncNeedAnswers{Questions: a.questions, Invalid: true}
	}
	if len(a.questions) > 0 {
		return &syncNeedAnswers{Questions: a.questions}
	}
	return nil
}

func (e *syncNeedAnswers) step() string {
	if e.Step != "" {
		return e.Step
	}
	return "sync"
}

// syncApplyCommand gives a person record a directly rerunnable command for one component.
func syncApplyCommand(id string, flags sessionFlags) string {
	quote := func(value string) string {
		if value == "" {
			return "''"
		}
		if strings.Trim(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:-") == "" {
			return value
		}
		return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
	}
	parts := []string{"rigger", "apply", "--only", quote(id)}
	if flags.repo != "" {
		parts = append(parts, "--repo", quote(flags.repo))
	}
	if flags.host != "" {
		parts = append(parts, "--host", quote(flags.host))
	}
	return strings.Join(parts, " ")
}

func (a *syncJSONAsker) ask(q map[string]any, options []string, fallback string) string {
	id := q["id"].(string)
	v, ok := a.answers[id]
	if !ok {
		a.questions = append(a.questions, q)
		return fallback
	}
	for _, option := range options {
		if option == v {
			return v
		}
	}
	a.questions = append(a.questions, q)
	a.err = fmt.Errorf("invalid answer for %s", id)
	return fallback
}
func (a *syncJSONAsker) hash(data string) string {
	if a.runner != nil {
		res, err := a.runner.Run(a.ctx, sh.Cmd{Path: "git", Args: []string{"-C", a.repo, "hash-object", "--stdin"}, Stdin: strings.NewReader(data)})
		if err == nil && res.Code == 0 {
			value := strings.TrimSpace(res.Output)
			if len(value) >= 7 {
				return value[:7]
			}
		}
	}
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:4])
}
func (a *syncJSONAsker) DecideRetired(r syncflow.Retired, _ []syncer.Change) bool {
	return a.ask(map[string]any{"id": "layouts:" + r.Dir, "kind": "layouts", "dir": r.Dir, "default": "drop", "options": []string{"drop", "keep"}}, []string{"drop", "keep"}, "keep") == "drop"
}
func (a *syncJSONAsker) DecideStrays(prompt string, brewfiles int) (string, bool, bool) {
	name := strings.TrimSpace(strings.SplitN(prompt, " [", 2)[0])
	options := make([]string, 0, brewfiles+2)
	for i := 1; i <= brewfiles; i++ {
		options = append(options, fmt.Sprint(i))
	}
	options = append(options, "ignore", "later")
	v := a.ask(map[string]any{"id": "stray:brew:" + name, "kind": "stray", "text": name, "options": options}, options, "later")
	switch v {
	case "ignore":
		return "i", false, true
	case "later":
		return "", false, true
	default:
		return v, false, true
	}
}
func (a *syncJSONAsker) DecideStray(st syncer.Stray, targets []strayTarget) (string, bool) {
	values := make([]string, 0, len(targets)+2)
	options := make([]any, 0, len(targets)+2)
	files := map[string]string{}
	for _, target := range targets {
		value := brewfileLabel(target.File)
		values = append(values, value)
		files[value] = target.File
		options = append(options, map[string]any{"value": value, "file": target.File, "profiles": jsonStrings(target.Profiles), "here": target.Here})
	}
	values = append(values, "ignore", "later")
	options = append(options, map[string]any{"value": "ignore"}, map[string]any{"value": "later"})
	text := st.Desc
	if text == "" {
		text = st.Name
	}
	v := a.ask(map[string]any{"id": "stray:" + st.Kind + ":" + st.Name, "kind": "stray", "text": text, "options": options}, values, "later")
	if file, ok := files[v]; ok {
		return file, true
	}
	return v, true
}
func (a *syncJSONAsker) DecideFiles(changes []syncer.Change) (commit, skip []string) {
	for _, ch := range changes {
		h := a.hash(ch.Path)
		if a.runner != nil {
			if res, err := a.runner.Run(a.ctx, sh.Cmd{Path: "git", Args: []string{"-C", a.repo, "hash-object", ch.Path}}); err == nil && res.Code == 0 {
				value := strings.TrimSpace(res.Output)
				if len(value) > 7 {
					h = value[:7]
				}
			}
		}
		id := fmt.Sprintf("file:%s@%s", ch.Path, h)
		q := map[string]any{"id": id, "kind": "file", "path": ch.Path, "state": ch.State(), "options": []string{"commit", "skip"}}
		if ch.From != "" {
			q["from"] = ch.From
		}
		if a.ask(q, []string{"commit", "skip"}, "skip") == "commit" {
			commit = append(commit, ch.Path)
		} else {
			skip = append(skip, ch.Path)
		}
	}
	return
}
func (a *syncJSONAsker) DecideKeys(questions []syncflow.KeyQuestion) []syncflow.KeyDecision {
	var out []syncflow.KeyDecision
	for _, q := range questions {
		id := fmt.Sprintf("key:%s#%s@%s", q.Path, q.Key, a.hash(q.Value))
		v := a.ask(map[string]any{"id": id, "kind": "owned_key", "path": q.Path, "key": q.Key, "here": q.Value, "repo": q.RepoValue, "why": q.Reason, "default": "keep", "options": []string{"keep", "share"}}, []string{"keep", "share"}, "keep")
		out = append(out, syncflow.KeyDecision{Path: q.Path, Key: q.Key, Keep: v == "keep"})
	}
	return out
}
func (a *syncJSONAsker) DecideClash(files []string) (discard []string) {
	for _, file := range files {
		hash := a.hash(file)
		if data, err := os.ReadFile(filepath.Join(a.repo, filepath.FromSlash(file))); err == nil {
			hash = a.hash(string(data))
		}
		id := fmt.Sprintf("clash:%s@%s", file, hash)
		if a.ask(map[string]any{"id": id, "kind": "clash", "path": file, "default": "keep", "options": []string{"discard", "keep"}}, []string{"discard", "keep"}, "keep") == "discard" {
			discard = append(discard, file)
		}
	}
	return discard
}

// DecideLinks asks about each link whose target became a real file of other content; apply and
// sync ask it the same way.
func (a *syncJSONAsker) DecideLinks(statuses []engine.ComponentStatus, home string) engine.Decisions {
	d := engine.Decisions{Adopt: map[string]bool{}, Leave: map[string]bool{}}
	options := []string{"adopt", "keep", "leave"}
	for _, cs := range statuses {
		for _, act := range cs.Actions {
			if act.Kind != engine.KindLink || act.Status != action.Differs {
				continue
			}
			path := sh.Tilde(home, act.Target)
			switch a.ask(map[string]any{"id": "link:" + path, "kind": "replaced_link", "component": cs.ID(), "path": path, "options": options}, options, "leave") {
			case "adopt":
				d.Adopt[act.Key()] = true
			case "leave":
				d.Leave[act.Key()] = true
			}
		}
	}
	return d
}
func (a *syncJSONAsker) DecideIncoming(pending []engine.ComponentStatus) (apply []engine.ComponentStatus, drop []int) {
	for i, cs := range pending {
		v := a.ask(map[string]any{"id": "component:" + cs.ID(), "kind": "component", "title": cs.Component.Title, "steps": cs.Steps(), "options": []string{"apply", "drop", "later"}}, []string{"apply", "drop", "later"}, "later")
		switch v {
		case "apply":
			apply = append(apply, cs)
		case "drop":
			drop = append(drop, i)
		}
	}
	return
}
