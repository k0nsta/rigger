package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/app"
	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/jsonkeys"
	"github.com/k0nsta/rigger/internal/jsonout"
	"github.com/k0nsta/rigger/internal/manifest"
	"github.com/k0nsta/rigger/internal/repo"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/state"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
)

func (c *cli) sync(ctx context.Context, args []string) error {
	var f sessionFlags
	var yes, noPush bool
	var answersRaw string
	fs := newFlagSet("sync", c.err)
	f.register(fs)
	fs.BoolVar(&yes, "yes", false, "commit every change and apply without asking")
	fs.BoolVar(&noPush, "no-push", false, "commit and pull, but do not push")
	fs.StringVar(&answersRaw, "answers", "", "JSON answers for a sync round, or - for stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !yes && !c.isTTY && !c.jsonMode {
		return errors.New("stdin is not a terminal: pass --yes")
	}
	s, sel, err := f.open(c.home)
	// a machine with no host file also has no profile: name the host file, which is the fix
	if s != nil && s.HostFile == nil {
		return fmt.Errorf("hosts/%s.yaml %w: run rigger (or rigger apply) on this machine first", s.Host, app.ErrNoHost)
	}
	if err != nil {
		return err
	}
	c.rememberSecrets(s)
	lock, err := app.AcquireLock(ctx, s.Home, s.Repo)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	c.noteElsewhere(s)
	if rebaseInProgress(ctx, s.Exec, s.Repo) {
		return syncer.ErrRebaseInProgress
	}
	if c.jsonMode {
		logf, err := openRunLog(s.Home)
		if err != nil {
			return err
		}
		c.jsonLog = sh.Tilde(s.Home, logf.Name())
		c.out = logf
		defer func() { _ = logf.Close() }()
	}
	answers := map[string]string{}
	if answersRaw != "" {
		var data []byte
		if answersRaw == "-" {
			var e error
			data, e = io.ReadAll(c.in)
			if e != nil {
				return e
			}
		} else {
			data = []byte(answersRaw)
		}
		if err := json.Unmarshal(data, &answers); err != nil || answers == nil {
			return fmt.Errorf("--answers must be a JSON object of string values")
		}
	}
	// sync commits and pushes the checkout's branch: a session working on a feature branch
	// in the live checkout must not get this machine's changes mixed into it
	if head, err := repo.ReadHead(ctx, s.Exec, s.Repo); err == nil && head.OffDefault() {
		return &fixableError{
			kind: jsonout.KindOffDefaultBranch,
			fix:  []string{fmt.Sprintf("git -C %s switch %s", sh.Tilde(s.Home, head.Dir), head.Default)},
			err:  fmt.Errorf("%s, and sync would commit to it.\n%s", head.Problem(), head.Fix(s.Home)),
		}
	}
	sy := &syncer.Syncer{Repo: s.Repo, Runner: s.Exec, Overrides: s.HostFile.Overrides}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	if err := registerFilter(ctx, s.Repo, s.Host, binary, s.HostFile.Overrides, s.Exec); err != nil {
		return err
	}
	in := bufio.NewReader(c.in)
	var asker syncflow.Asker = &syncPrompt{c: c, in: in, yes: yes}
	if c.jsonMode {
		asker = &syncJSONAsker{answers: answers, ctx: ctx, runner: s.Exec, repo: s.Repo}
	}
	deps := &syncDependencies{c: c, flags: f, session: s, selection: sel, syncer: sy, in: in, yes: yes, noPush: noPush, skipLayouts: answersRaw != ""}
	err = syncflow.Run(ctx, deps, asker, syncReporter{c: c})
	if c.jsonMode {
		c.jsonData = map[string]any{"applied": jsonStrings(deps.applied), "left": jsonStrings(deps.left), "dropped": jsonStrings(deps.dropped), "not_dropped": jsonStrings(deps.notDropped), "uncommitted": jsonStrings(deps.uncommitted), "pushed": deps.pushed, "ahead": deps.ahead}
		if len(deps.person) > 0 {
			c.jsonData["person"] = deps.person
		}
	}
	return err
}

func jsonStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func rebaseInProgress(ctx context.Context, runner syncer.Runner, repoDir string) bool {
	for _, name := range []string{"rebase-merge", "rebase-apply"} {
		res, err := runner.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", repoDir, "rev-parse", "--git-path", name}})
		if err == nil && res.Code == 0 {
			p := strings.TrimSpace(res.Output)
			if !filepath.IsAbs(p) {
				p = filepath.Join(repoDir, p)
			}
			if _, err := os.Stat(p); err == nil {
				return true
			}
		}
	}
	return false
}

type syncPrompt struct {
	c   *cli
	in  *bufio.Reader
	yes bool
}

func (a *syncPrompt) DecideRetired(r syncflow.Retired, files []syncer.Change) bool {
	prompt := fmt.Sprintf("  drop this machine's %d changed snapshot file(s) in %s? the app's own files stay as they are [Y/n] ", len(files), r.Dir)
	return a.yes || a.c.confirmDefault(a.in, prompt, true)
}
func (a *syncPrompt) DecideStrays(prompt string, brewfiles int) (answer string, all, ok bool) {
	return a.c.askStray(a.in, prompt, brewfiles)
}
func (a *syncPrompt) DecideFiles(changes []syncer.Change) (commit, skip []string) {
	commit = a.c.pickFiles(changes, a.in, a.yes)
	picked := map[string]bool{}
	for _, f := range commit {
		picked[f] = true
	}
	for _, ch := range changes {
		if !picked[ch.Path] {
			skip = append(skip, ch.Path)
		}
	}
	return commit, skip
}
func (a *syncPrompt) DecideKeys(questions []syncflow.KeyQuestion) []syncflow.KeyDecision {
	var out []syncflow.KeyDecision
	for _, q := range questions {
		fmt.Fprintf(a.c.out, "%s: %s is %s here, %s in the repo (%s)\n", q.Path, q.Key, q.Value, q.RepoValue, q.Reason)
		keep := a.yes || a.keepKeyDefault(a.in)
		out = append(out, syncflow.KeyDecision{Path: q.Path, Key: q.Key, Keep: keep})
	}
	return out
}

func (a *syncPrompt) keepKeyDefault(in *bufio.Reader) bool {
	for {
		fmt.Fprint(a.c.out, "  keep it for this machine, or share it? [K/s] ")
		line, err := in.ReadString('\n')
		answer := strings.ToLower(strings.TrimSpace(line))
		if err != nil && line == "" {
			fmt.Fprintln(a.c.out)
			return true
		}
		switch answer {
		case "", "k", "keep":
			return true
		case "s", "share":
			return false
		default:
			fmt.Fprintln(a.c.out, "  answer k (keep) or s (share)")
		}
	}
}
func (a *syncPrompt) DecideClash(files []string) []string {
	if a.c.confirm(a.in, "drop your edits to them and take the repo's version? [y/N] ") {
		return files
	}
	return nil
}
func (a *syncPrompt) DecideIncoming(pending []engine.ComponentStatus) (apply []engine.ComponentStatus, drop []int) {
	return a.c.askApply(a.in, pending)
}

type syncReporter struct{ c *cli }

func (r syncReporter) Step(s string)         { fmt.Fprintln(r.c.out, s) }
func (r syncReporter) Line(s string)         { fmt.Fprintln(r.c.out, s) }
func (r syncReporter) Event(ev engine.Event) { r.c.printEvent(ev) }

type syncDependencies struct {
	c                                               *cli
	flags                                           sessionFlags
	session                                         *app.Session
	selection                                       app.Selection
	syncer                                          *syncer.Syncer
	in                                              *bufio.Reader
	yes, noPush                                     bool
	skipLayouts                                     bool
	applied, left, dropped, notDropped, uncommitted []string
	pushed                                          bool
	ahead                                           int
	person                                          []syncflow.PersonItem
}

func (d *syncDependencies) PersonItems() []syncflow.PersonItem { return d.person }

func (d *syncDependencies) RecordUncommitted(files []string) {
	d.uncommitted = append(d.uncommitted, files...)
}

func (d *syncDependencies) ExportLayouts(ctx context.Context) []syncflow.Retired {
	old := d.c.exportLayoutsMode(ctx, d.session, d.selection, d.syncer, !d.skipLayouts)
	retired := make([]syncflow.Retired, 0, len(old))
	for _, r := range old {
		retired = append(retired, syncflow.Retired{Name: r.name, Dir: r.dir})
	}
	return retired
}
func (d *syncDependencies) DropRetired(ctx context.Context, retired []syncflow.Retired, asker syncflow.Asker) error {
	old := make([]retiredLayouts, 0, len(retired))
	for _, r := range retired {
		old = append(old, retiredLayouts{name: r.Name, dir: r.Dir})
	}
	return d.c.dropRetiredLayoutsWithAsker(ctx, d.syncer, old, asker)
}
func (d *syncDependencies) HandleStrays(ctx context.Context, asker syncflow.Asker) error {
	if d.session.Platform != manifest.Darwin {
		return nil
	}
	return d.c.handleStraysWithAsker(ctx, d.session, d.selection, asker, d.yes)
}
func (d *syncDependencies) Changes(ctx context.Context) ([]syncer.Change, error) {
	if err := d.restatOwned(ctx); err != nil {
		return nil, err
	}
	return d.syncer.Changes(ctx)
}
func (d *syncDependencies) restatOwned(ctx context.Context) error {
	if d.session.HostFile == nil {
		return nil
	}
	var paths []string
	for path := range d.session.HostFile.Overrides {
		paths = append(paths, path)
	}
	return d.syncer.RestatOwned(ctx, paths)
}
func (d *syncDependencies) Warnings(ctx context.Context, changes []syncer.Change) ([]string, error) {
	var sources []string
	for _, component := range d.session.Manifest.Components {
		for _, link := range component.Links {
			sources = append(sources, action.NewLink(d.session.Engine.Env, link).Rel)
		}
	}
	return d.syncer.HomePathWarnings(ctx, changes, sources, d.session.Home)
}
func (d *syncDependencies) Commit(ctx context.Context, files []string) ([]string, error) {
	return d.syncer.Commit(ctx, d.session.Host, files)
}
func (d *syncDependencies) KeyQuestions(ctx context.Context, changes []syncer.Change) ([]syncflow.KeyQuestion, error) {
	var out []syncflow.KeyQuestion
	for _, change := range changes {
		if !strings.HasSuffix(change.Path, ".json") || change.State() == "deleted" || !d.linkOwnsPath(change.Path) {
			continue
		}
		live, err := os.ReadFile(filepath.Join(d.session.Repo, filepath.FromSlash(change.Path)))
		if err != nil || !json.Valid(live) {
			continue
		}
		head, err := d.session.Exec.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", d.session.Repo, "show", "HEAD:" + change.Path}})
		if err != nil || !json.Valid([]byte(head.Output)) {
			continue
		}
		var current, previous any
		if json.Unmarshal(live, &current) != nil || json.Unmarshal([]byte(head.Output), &previous) != nil {
			continue
		}
		values := flattenJSON(current, "")
		oldValues := flattenJSON(previous, "")
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if bytes.Equal(bytes.TrimSpace(values[key]), bytes.TrimSpace(oldValues[key])) {
				continue
			}
			if d.session.HostFile.Overrides[change.Path] != nil {
				if _, owned := d.session.HostFile.Overrides[change.Path][key]; owned {
					continue
				}
			}
			if d.session.Local.SharedKeys[change.Path] != nil && contains(d.session.Local.SharedKeys[change.Path], key) {
				continue
			}
			reason := ""
			v := string(values[key])
			if strings.Contains(v, d.session.Home) {
				reason = "contains this machine's home path"
			}
			if reason == "" && strings.Contains(v, d.session.Host) {
				reason = "contains this machine's host name"
			}
			if reason == "" && hostOwnsKey(d.session.Repo, d.session.Host, change.Path, key) {
				reason = "another machine owns this key"
			}
			if reason == "" && (key == "model" || key == "effortLevel") {
				reason = "known per-machine setting"
			}
			if reason == "" {
				continue
			}
			value, repoValue := scrubKeyValue(v, d.session.Home, d.session.Host), scrubKeyValue(string(oldValues[key]), d.session.Home, d.session.Host)
			if key == "env" || strings.HasPrefix(key, "env.") {
				value, repoValue = "<redacted>", "<redacted>"
			}
			out = append(out, syncflow.KeyQuestion{Path: change.Path, Key: key, Value: value, RepoValue: repoValue, Reason: reason})
		}
	}
	return out, nil
}

func (d *syncDependencies) linkOwnsPath(repoPath string) bool {
	if d.session.Manifest == nil {
		return true
	}
	repoPath = filepath.Clean(filepath.FromSlash(repoPath))
	for _, component := range d.session.Manifest.Components {
		for _, link := range component.Links {
			root := filepath.Clean(filepath.FromSlash(action.NewLink(d.session.Engine.Env, link).Rel))
			if rel, err := filepath.Rel(root, repoPath); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}
func (d *syncDependencies) KeepKey(ctx context.Context, q syncflow.KeyQuestion) error {
	data, err := os.ReadFile(filepath.Join(d.session.Repo, filepath.FromSlash(q.Path)))
	if err != nil {
		return err
	}
	v, found, err := jsonkeys.Get(data, q.Key)
	if err != nil || !found {
		return err
	}
	var value any
	if err = json.Unmarshal(v, &value); err != nil {
		return err
	}
	hf := d.session.HostFile
	if hf.Overrides == nil {
		hf.Overrides = map[string]map[string]any{}
	}
	if hf.Overrides[q.Path] == nil {
		hf.Overrides[q.Path] = map[string]any{}
	}
	hf.Overrides[q.Path][q.Key] = value
	if err = hf.Save(state.HostPath(d.session.Repo, d.session.Host)); err != nil {
		return err
	}
	d.syncer.Overrides = hf.Overrides
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	if err = registerFilter(ctx, d.session.Repo, d.session.Host, bin, hf.Overrides, d.session.Exec); err != nil {
		return err
	}
	_, err = d.syncer.Commit(ctx, d.session.Host, []string{filepath.ToSlash(filepath.Join("hosts", d.session.Host+".yaml"))})
	return err
}
func (d *syncDependencies) ShareKey(_ context.Context, q syncflow.KeyQuestion) error {
	keys := d.session.Local.SharedKeys[q.Path]
	if !contains(keys, q.Key) {
		keys = append(keys, q.Key)
		sort.Strings(keys)
		d.session.Local.SharedKeys[q.Path] = keys
	}
	return d.session.Local.Save(d.session.LocalPath)
}
func flattenJSON(v any, prefix string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if obj, ok := v.(map[string]any); ok {
		for k, value := range obj {
			escaped := strings.ReplaceAll(strings.ReplaceAll(k, "\\", "\\\\"), ".", "\\.")
			next := escaped
			if prefix != "" {
				next = prefix + "." + escaped
			}
			for p, b := range flattenJSON(value, next) {
				out[p] = b
			}
		}
		return out
	}
	b, _ := json.Marshal(v)
	out[prefix] = b
	return out
}
func hostOwnsKey(repoDir, currentHost, path, key string) bool {
	entries, err := os.ReadDir(filepath.Join(repoDir, "hosts"))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		if strings.TrimSuffix(entry.Name(), ".yaml") == currentHost {
			continue
		}
		hf, err := state.LoadHost(filepath.Join(repoDir, "hosts", entry.Name()))
		if err == nil && hf != nil {
			if _, ok := hf.Overrides[path][key]; ok {
				return true
			}
		}
	}
	return false
}
func scrubKeyValue(value, home, host string) string {
	value = strings.ReplaceAll(value, home, "<home>")
	value = strings.ReplaceAll(value, host, "<host>")
	if strings.Contains(value, "\"env\"") {
		return "<redacted>"
	}
	return value
}
func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
func (d *syncDependencies) CheckClash(ctx context.Context, asker syncflow.Asker) error {
	dirty, err := gitPathList(ctx, d.session.Exec, d.session.Repo, "diff", "--name-only", "-z", "HEAD")
	if err != nil || len(dirty) == 0 {
		return err
	}
	if err := d.syncer.Fetch(ctx); err != nil {
		return err
	}
	upstream, err := gitPathList(ctx, d.session.Exec, d.session.Repo, "diff", "--name-only", "-z", "HEAD...@{u}")
	if err != nil {
		return err
	}
	remote := map[string]bool{}
	for _, file := range upstream {
		remote[file] = true
	}
	var clashes []string
	for _, file := range dirty {
		if remote[file] {
			clashes = append(clashes, file)
		}
	}
	if len(clashes) == 0 {
		return nil
	}
	clashErr := &syncer.UncommittedError{Files: clashes}
	if d.yes {
		return clashErr
	}
	fmt.Fprintf(d.c.out, "%v\n", clashErr)
	drop := map[string]bool{}
	for _, file := range asker.DecideClash(clashes) {
		drop[file] = true
	}
	// an open question stops the round before any edit is dropped
	if stop, ok := asker.(syncflow.AnswerStopper); ok && stop.AnswerError() != nil {
		return stop.AnswerError()
	}
	if err := d.discardClashes(ctx, drop); err != nil {
		return err
	}
	var kept []string
	for _, file := range clashes {
		if !drop[file] {
			kept = append(kept, file)
		}
	}
	if len(kept) > 0 {
		return fmt.Errorf("%w: sync stopped, your edits are kept\n  run rigger sync again and either pick them to commit your edit, or drop your edit when it asks", &syncer.UncommittedError{Files: kept})
	}
	return nil
}

// discardClashes drops the local edits to the picked files.
func (d *syncDependencies) discardClashes(ctx context.Context, drop map[string]bool) error {
	if len(drop) == 0 {
		return nil
	}
	changes, err := d.syncer.Changes(ctx)
	if err != nil {
		return err
	}
	var discard []syncer.Change
	for _, change := range changes {
		if drop[change.Path] {
			discard = append(discard, change)
		}
	}
	if err := d.syncer.Discard(ctx, discard); err != nil {
		return err
	}
	fmt.Fprintf(d.c.out, "dropped your edits to %d file(s)\n", len(discard))
	return nil
}

func (d *syncDependencies) Pull(ctx context.Context, _ syncflow.Asker) error {
	if err := d.captureLiveOverrides(ctx); err != nil {
		return err
	}
	if err := d.restatOwned(ctx); err != nil {
		return err
	}
	err := d.syncer.Pull(ctx)
	if errors.Is(err, syncer.ErrConflict) {
		dir := sh.Tilde(d.session.Home, d.session.Repo)
		return &fixableError{
			kind: jsonout.KindConflict,
			fix:  []string{"git -C " + dir + " pull --rebase", "git -C " + dir + " add <file>", "git -C " + dir + " rebase --continue", "rigger sync"},
			err:  fmt.Errorf("%w\nresolve it by hand:\n%s", err, conflictFix(dir)),
		}
	}
	if errors.Is(err, syncer.ErrUncommitted) {
		return fmt.Errorf("%w\n  run rigger sync again and either pick them to commit your edit, or drop your edit when it asks", err)
	}
	return err
}
func (d *syncDependencies) captureLiveOverrides(ctx context.Context) error {
	hf := d.session.HostFile
	if hf == nil || len(hf.Overrides) == 0 {
		return nil
	}
	changed := false
	for _, component := range d.session.Manifest.Components {
		for _, link := range component.Links {
			resolved := action.NewLink(d.session.Engine.Env, link)
			root := filepath.Clean(filepath.FromSlash(resolved.Rel))
			for path, owned := range hf.Overrides {
				rel, relErr := filepath.Rel(root, filepath.Clean(filepath.FromSlash(path)))
				if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || len(owned) == 0 {
					continue
				}
				livePath := resolved.Dst
				if rel != "." {
					livePath = filepath.Join(livePath, rel)
				}
				data, err := os.ReadFile(livePath)
				if err != nil || !json.Valid(data) {
					continue
				}
				for key, old := range owned {
					raw, found, err := jsonkeys.Get(data, key)
					if err != nil || !found {
						continue
					}
					var value any
					if json.Unmarshal(raw, &value) != nil {
						continue
					}
					before, _ := json.Marshal(old)
					after, _ := json.Marshal(value)
					if !bytes.Equal(before, after) {
						owned[key] = value
						changed = true
					}
				}
			}
		}
	}
	if !changed {
		return nil
	}
	if err := hf.Save(state.HostPath(d.session.Repo, d.session.Host)); err != nil {
		return err
	}
	d.syncer.Overrides = hf.Overrides
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	if err = registerFilter(ctx, d.session.Repo, d.session.Host, bin, hf.Overrides, d.session.Exec); err != nil {
		return err
	}
	_, err = d.syncer.Commit(ctx, d.session.Host, []string{filepath.ToSlash(filepath.Join("hosts", d.session.Host+".yaml"))})
	return err
}
func (d *syncDependencies) ApplyIncoming(ctx context.Context, asker syncflow.Asker, _ syncflow.Reporter) ([]string, []string, error) {
	s, sel, err := d.flags.open(d.c.home)
	if err != nil {
		return nil, nil, err
	}
	d.c.rememberSecrets(s)
	if d.c.jsonMode {
		s.PrepareJSONStatus(ctx, sel)
	}
	tracker := &personTracker{flags: d.flags}
	failed, skipped, err := d.c.applyFromRepoWithAsker(ctx, s, sel, d.syncer, d.in, asker, d.yes, tracker)
	d.left = append(d.left, skipped...)
	d.applied = append(d.applied, tracker.applied...)
	if jsonAsker, ok := asker.(*syncJSONAsker); ok {
		d.dropped = append(d.dropped, jsonAsker.dropped...)
		d.notDropped = append(d.notDropped, jsonAsker.notDropped...)
	}
	d.person = tracker.items
	return failed, skipped, err
}
func (d *syncDependencies) NoPush() bool { return d.noPush }
func (d *syncDependencies) Ahead(ctx context.Context) int {
	d.ahead = d.syncer.Ahead(ctx)
	return d.ahead
}
func (d *syncDependencies) Push(ctx context.Context) error {
	if err := d.syncer.Push(ctx); err != nil {
		return err
	}
	d.pushed = true
	d.ahead = d.syncer.Ahead(ctx)
	return nil
}

// applyFromRepo lists what the pulled repo would change here and why each component is
// picked, applies the chosen ones, and lets the others be dropped from this host for good.
func (c *cli) applyFromRepoWithAsker(ctx context.Context, s *app.Session, sel app.Selection, sy *syncer.Syncer, in *bufio.Reader, asker syncflow.Asker, yes bool, tracker *personTracker) (failed, skipped []string, err error) {
	res, statuses, err := s.Plan(ctx, sel)
	if err != nil {
		return nil, nil, err
	}
	var waitingSecrets []string
	secretStatuses := map[string]engine.ComponentStatus{}
	var pending []engine.ComponentStatus
	for _, cs := range statuses {
		if cs.State == action.NeedsSecret {
			waitingSecrets = append(waitingSecrets, cs.ID())
			secretStatuses[cs.ID()] = cs
		} else if !cs.Settled() && !cs.OfferOnly() {
			pending = append(pending, cs)
		}
	}
	if len(waitingSecrets) > 0 {
		fmt.Fprintf(c.out, "\nwaiting for a secret: %s\n", strings.Join(waitingSecrets, ", "))
		if missing := engine.MissingSecrets(statuses, s.Secrets); len(missing) > 0 {
			fmt.Fprint(c.out, missingSecrets(s.Home, missing, "components needing them are skipped"))
		}
	}
	if len(pending) == 0 && len(secretStatuses) == 0 {
		return nil, nil, nil
	}
	if len(pending) > 0 {
		fmt.Fprintf(c.out, "\n%d component(s) to apply from the repo:\n", len(pending))
	}
	for i, cs := range pending {
		why := s.Origin(sel, res, cs.ID())
		fmt.Fprintf(c.out, "  [%d] %s (%s)\n", i+1, cs.ID(), cs.State)
		for _, step := range cs.Steps() {
			fmt.Fprintf(c.out, "      %s\n", step)
		}
		if why != "" {
			fmt.Fprintf(c.out, "      %s\n", why)
		}
	}

	apply := pending
	if !yes {
		var drop []int
		apply, drop = asker.DecideIncoming(pending)
		if stop, ok := asker.(syncflow.AnswerStopper); ok && stop.AnswerError() != nil {
			return nil, nil, stop.AnswerError()
		}
		var dropped []string
		for _, i := range drop {
			id := pending[i].ID()
			if err := s.DropFromHost(id); err != nil {
				if recorder, ok := asker.(interface{ RecordDrop(string, bool) }); ok {
					recorder.RecordDrop(id, false)
				}
				fmt.Fprintf(c.out, "  %s stays: %v\n", id, err)
				continue
			}
			if recorder, ok := asker.(interface{ RecordDrop(string, bool) }); ok {
				recorder.RecordDrop(id, true)
			}
			dropped = append(dropped, id)
		}
		if len(dropped) > 0 {
			hostFile := filepath.ToSlash(filepath.Join("hosts", s.Host+".yaml"))
			fmt.Fprintf(c.out, "dropped %s from %s (rigger never uninstalls: remove what is already there by hand)\n", strings.Join(dropped, ", "), hostFile)
			if _, err := sy.Commit(ctx, s.Host, []string{hostFile}); err != nil {
				return nil, nil, err
			}
		}
	}
	if len(apply) == 0 && len(secretStatuses) == 0 {
		return nil, nil, nil
	}
	selected := map[string]bool{}
	for _, cs := range apply {
		selected[cs.ID()] = true
	}
	for id := range secretStatuses {
		selected[id] = true
	}
	applyStatuses := make([]engine.ComponentStatus, 0, len(selected))
	for _, cs := range statuses {
		if selected[cs.ID()] {
			applyStatuses = append(applyStatuses, cs)
		}
	}

	var d engine.Decisions
	if jsonAsker, ok := asker.(*syncJSONAsker); ok {
		d = jsonAsker.DecideLinks(applyStatuses, s.Home)
		if err := jsonAsker.AnswerError(); err != nil {
			return nil, nil, err
		}
	} else {
		d = c.decideReplacedLinks(in, applyStatuses, yes, s.Home)
	}
	stop, err := s.StartAskpass(c.sudoPassword(tracker))
	if err != nil {
		return nil, nil, err
	}
	defer stop()
	d.Running = processRunning(ctx, s.Exec)
	printKeptSeeds(c.out, applyStatuses)
	outcomes := s.Engine.Apply(ctx, applyStatuses, d, func(ev engine.Event) {
		if c.jsonMode {
			tracker.event(ev)
		}
		c.printEvent(ev)
	})
	if err := s.Local.Save(s.LocalPath); err != nil {
		return nil, nil, err
	}
	for _, o := range outcomes {
		switch o.Kind {
		case engine.Done:
			tracker.applied = append(tracker.applied, o.Component)
		case engine.Failed:
			failed = append(failed, o.Component)
		case engine.Skipped:
			skipped = append(skipped, o.Component)
		}
	}
	if c.jsonMode {
		tracker.items = collectPerson(applyStatuses, outcomes, tracker)
	}
	return failed, skipped, nil
}

// askChoice reads one answer from choices, the last of which is "" (just enter), asking again
// until it is one; input that ends returns "".
func (c *cli) askChoice(in *bufio.Reader, prompt string, choices ...string) string {
	for {
		fmt.Fprint(c.out, prompt)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(c.out)
			return ""
		}
		answer := strings.TrimSpace(line)
		for _, ch := range choices {
			if answer == ch {
				return answer
			}
		}
		fmt.Fprintf(c.out, "  type one of %s, or just enter\n", strings.Join(choices[:len(choices)-1], ", "))
	}
}

// askApply asks which pending components to apply and which to drop from this host,
// asking again until the answer parses. Prerequisites of an applied one are applied too.
func (c *cli) askApply(in *bufio.Reader, pending []engine.ComponentStatus) (apply []engine.ComponentStatus, drop []int) {
	for {
		fmt.Fprint(c.out, "apply which? (enter = all, none, numbers like 1 3; -2 drops 2 from this host): ")
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(c.out)
			return nil, nil // input closed: change nothing
		}
		picks, drops, ok := parseApplyAnswer(line, len(pending))
		if !ok {
			fmt.Fprintf(c.out, "  numbers go from 1 to %d; prefix one with - to drop it\n", len(pending))
			continue
		}
		chosen := map[string]bool{}
		for _, i := range picks {
			chosen[pending[i].ID()] = true
		}
		// a pending prerequisite of a chosen component has to run first
		byID := map[string]engine.ComponentStatus{}
		for _, cs := range pending {
			byID[cs.ID()] = cs
		}
		for changed := true; changed; {
			changed = false
			for id := range chosen {
				for _, req := range byID[id].Component.Requires {
					if _, ok := byID[req]; ok && !chosen[req] {
						chosen[req], changed = true, true
						fmt.Fprintf(c.out, "  also applying %s: %s needs it\n", req, id)
					}
				}
			}
		}
		for _, cs := range pending {
			if chosen[cs.ID()] {
				apply = append(apply, cs)
			}
		}
		return apply, drops
	}
}

// parseApplyAnswer reads "", "all", "none", and numbers (0-based in the result); "-n" drops
// n from this host. Numbers apply only those; drops alone apply the rest.
func parseApplyAnswer(line string, n int) (apply, drop []int, ok bool) {
	answer := strings.ToLower(strings.TrimSpace(line))
	all := func(skip map[int]bool) []int {
		var out []int
		for i := range n {
			if !skip[i] {
				out = append(out, i)
			}
		}
		return out
	}
	switch answer {
	case "", "all", "y", "yes":
		return all(nil), nil, true
	case "none", "n", "no":
		return nil, nil, true
	}
	none, dropped := false, map[int]bool{}
	for _, f := range strings.Fields(answer) {
		if f == "none" || f == "n" {
			none = true
			continue
		}
		neg := strings.HasPrefix(f, "-")
		k, err := strconv.Atoi(strings.TrimPrefix(f, "-"))
		if err != nil || k < 1 || k > n {
			return nil, nil, false
		}
		if neg {
			drop, dropped[k-1] = append(drop, k-1), true
		} else {
			apply = append(apply, k-1)
		}
	}
	for _, i := range apply {
		if dropped[i] {
			return nil, nil, false // both applied and dropped
		}
	}
	if len(apply) == 0 && !none {
		apply = all(dropped)
	}
	return apply, drop, true
}

func (c *cli) printEvent(ev engine.Event) {
	switch ev.Kind {
	case engine.Started:
		fmt.Fprintf(c.out, "\n==> %s\n", ev.Component)
	case engine.Line:
		fmt.Fprintf(c.out, "    %s\n", ev.Text)
	case engine.Failed:
		fmt.Fprintf(c.out, "    FAILED: %v\n", ev.Err)
	case engine.Skipped:
		fmt.Fprintf(c.out, "\n--  %s skipped: %v\n", ev.Component, ev.Err)
	}
}

func gitPathList(ctx context.Context, exec *sh.Exec, repo string, args ...string) ([]string, error) {
	result, err := exec.Run(ctx, sh.Cmd{Path: "git", Args: append([]string{"-C", repo}, args...), SplitStdout: true})
	if err != nil {
		return nil, err
	}
	if result.Code != 0 {
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), result.Output)
	}
	var paths []string
	for _, item := range strings.Split(result.Stdout, "\x00") {
		if item != "" {
			paths = append(paths, item)
		}
	}
	return paths, nil
}

// retiredLayouts is a layouts component this checkout still has but the remote's manifest
// no longer has (or no longer snapshots into the same dir).
type retiredLayouts struct {
	name string
	dir  string // repo-relative snapshot dir of this host, slash-separated
}

// exportLayouts snapshots app layouts of selected components for this host. A component the
// remote removed since this checkout last agreed with it is not exported: its snapshot would
// only clash with the pull that deletes it. Those are returned. A component that is new or moved
// only here is exported; without an answer from the remote every component is exported as before.
func (c *cli) exportLayoutsMode(ctx context.Context, s *app.Session, sel app.Selection, sy *syncer.Syncer, export bool) []retiredLayouts {
	res, err := s.Manifest.Resolve(s.Platform, sel.Picked)
	if err != nil {
		return nil
	}
	var base, upstream *manifest.Manifest
	fetched := false
	var retired []retiredLayouts
	for _, id := range res.Order {
		comp := s.Manifest.Component(id)
		if comp.Layouts == nil {
			continue
		}
		if !fetched {
			base, upstream, fetched = remoteManifests(ctx, sy), nil, true
			if base != nil {
				upstream = parseManifest(sy.UpstreamFile(ctx, manifest.FileName))
			}
		}
		src := layoutsSrc(comp)
		if base != nil && upstream != nil && layoutsSrc(base.Component(id)) == src && layoutsSrc(upstream.Component(id)) != src {
			name := comp.Title
			if name == "" {
				name = id
			}
			retired = append(retired, retiredLayouts{name: name, dir: path.Join(src, s.Host)})
			continue
		}
		l := action.NewLayouts(s.Engine.Env, *comp.Layouts)
		if !export {
			continue
		}
		if n, err := l.Export(s.Home, s.Host); err != nil {
			fmt.Fprintf(c.out, "warning: layouts of %s not exported: %v\n", id, err)
		} else if n > 0 {
			fmt.Fprintf(c.out, "exported %d layout file(s) of %s\n", n, id)
		}
	}
	return retired
}

// layoutsSrc is a component's snapshot dir, cleaned and slash-separated; "" without layouts.
func layoutsSrc(comp *manifest.Component) string {
	if comp == nil || comp.Layouts == nil {
		return ""
	}
	return path.Clean(filepath.ToSlash(comp.Layouts.Src))
}

// remoteManifests fetches and returns the manifest at the merge base of this checkout and its
// upstream; nil when offline, without an upstream, or when it does not parse (a newer schema),
// so callers fall back to the local manifest.
func remoteManifests(ctx context.Context, sy *syncer.Syncer) *manifest.Manifest {
	if err := sy.Fetch(ctx); err != nil {
		return nil
	}
	return parseManifest(sy.BaseFile(ctx, manifest.FileName))
}

func parseManifest(data []byte, ok bool) *manifest.Manifest {
	if !ok {
		return nil
	}
	m, err := manifest.Parse(data)
	if err != nil {
		return nil
	}
	return m
}

// dropRetiredLayouts offers to drop this host's leftover snapshot files of layouts components
// the remote removed (default yes: they are exports of the app's state, which stays as it is).
func (c *cli) dropRetiredLayoutsWithAsker(ctx context.Context, sy *syncer.Syncer, retired []retiredLayouts, asker syncflow.Asker) error {
	if len(retired) == 0 {
		return nil
	}
	changes, err := sy.Changes(ctx)
	if err != nil {
		return err
	}
	for _, r := range retired {
		var left []syncer.Change
		for _, ch := range changes {
			if strings.HasPrefix(ch.Path, r.dir+"/") {
				left = append(left, ch)
			}
		}
		fmt.Fprintf(c.out, "%s: removed from the repo on the remote, so not exported here any more\n", r.name)
		if len(left) == 0 {
			continue
		}
		if !asker.DecideRetired(syncflow.Retired{Name: r.name, Dir: r.dir}, left) {
			continue
		}
		if stop, ok := asker.(syncflow.AnswerStopper); ok && stop.AnswerError() != nil {
			return stop.AnswerError()
		}
		if err := sy.Discard(ctx, left); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "  dropped %d file(s) in %s\n", len(left), r.dir)
	}
	return nil
}

// warnHead warns when the setup repo is not on its default branch.
func (c *cli) warnHead(ctx context.Context, s *app.Session) {
	if head, err := repo.ReadHead(ctx, s.Exec, s.Repo); err == nil && head.OffDefault() {
		fmt.Fprintf(c.out, "warning: %s\n  %s\n\n", head.Problem(), head.Fix(s.Home))
	}
}

// handleStrays offers to add Homebrew packages installed outside any Brewfile.
func (c *cli) handleStrays(ctx context.Context, s *app.Session, sel app.Selection, in *bufio.Reader, yes bool) error {
	return c.handleStraysWithAsker(ctx, s, sel, &syncPrompt{c: c, in: in, yes: yes}, yes)
}

func (c *cli) handleStraysWithAsker(ctx context.Context, s *app.Session, sel app.Selection, asker syncflow.Asker, yes bool) error {
	var brewfiles []action.Brew
	var names []string
	var comps []*manifest.Component
	for i := range s.Manifest.Components {
		comp := &s.Manifest.Components[i]
		if comp.Brewfile == "" || !comp.Supports(s.Platform) {
			continue
		}
		b, err := action.NewBrew(s.Engine.Env, comp.Brewfile)
		if err != nil {
			return err
		}
		brewfiles = append(brewfiles, b)
		names = append(names, comp.Brewfile)
		comps = append(comps, comp)
	}
	if len(brewfiles) == 0 {
		return nil
	}
	strays, err := syncer.Strays(ctx, s.Exec, brewfiles, s.HostFile.IgnorePackages)
	if err != nil || len(strays) == 0 {
		return nil //nolint:nilerr // no Homebrew here: nothing to report
	}
	fmt.Fprintf(c.out, "\n%d Homebrew package(s) installed here are in no Brewfile:\n", len(strays))
	width := 0
	for _, st := range strays {
		width = max(width, len(st.Kind)+1+len(st.Name))
	}
	for _, st := range strays {
		fmt.Fprintln(c.out, strings.TrimRight(fmt.Sprintf("  %-*s  %s", width, st.Kind+" "+st.Name, st.Desc), " "))
	}
	if yes {
		fmt.Fprintln(c.out, "(run rigger sync in a terminal to add or ignore them)")
		return nil
	}
	hostFile := state.HostPath(s.Repo, s.Host)
	if rel, err := filepath.Rel(s.Repo, hostFile); err == nil {
		hostFile = rel
	}
	last := len(brewfiles)
	fmt.Fprintln(c.out, "\nFor each package, type where it goes:")
	targets := strayTargets(s, sel, comps)
	c.printTargets(s, comps, targets)
	fmt.Fprintf(c.out, "  %-*s keep it on %s only (ignore_packages in %s)\n", targetPad, "i", s.Host, hostFile)
	fmt.Fprintf(c.out, "  %-*s decide later; asked again on the next sync\n", targetPad, "enter")
	fmt.Fprintf(c.out, "  %-*s a trailing * gives the rest the same answer\n\n", targetPad, "2*")

	var ignored []string
	added := map[string]int{}
	answer, all := "", false
	for _, st := range strays {
		prompt := fmt.Sprintf("%s [1-%d/i/enter]: ", st.Name, last)
		if all {
			fmt.Fprintln(c.out, prompt+answer)
		} else {
			var ok bool
			if detailed, yes := asker.(interface {
				DecideStray(syncer.Stray, []strayTarget) (string, bool)
			}); yes {
				var target string
				target, ok = detailed.DecideStray(st, targets)
				answer = ""
				if target == "ignore" {
					answer = "i"
				}
				for i, name := range names {
					if name == target {
						answer = strconv.Itoa(i + 1)
						break
					}
				}
			} else {
				answer, all, ok = asker.DecideStrays(prompt, len(brewfiles))
			}
			if !ok {
				break // input closed: leave the rest for later
			}
		}
		if stop, ok := asker.(syncflow.AnswerStopper); ok && stop.AnswerError() != nil {
			return stop.AnswerError()
		}
		switch answer {
		case "":
		case "i":
			ignored = append(ignored, st.Name)
		default:
			n, _ := strconv.Atoi(answer)
			if err := syncer.AddToBrewfile(brewfiles[n-1].File, st); err != nil {
				return err
			}
			added[names[n-1]]++
		}
	}
	if len(ignored) > 0 {
		s.HostFile.IgnorePackages = append(s.HostFile.IgnorePackages, ignored...)
		if err := s.HostFile.Save(state.HostPath(s.Repo, s.Host)); err != nil {
			return err
		}
	}
	for _, n := range names {
		if added[n] > 0 {
			fmt.Fprintf(c.out, "added %d package(s) to %s\n", added[n], n)
		}
	}
	if len(ignored) > 0 {
		fmt.Fprintf(c.out, "ignored %d package(s) on %s\n", len(ignored), s.Host)
	}
	fmt.Fprintln(c.out)
	return nil
}

// targetPad is the width of the answer column in the stray legend.
const targetPad = 6

// printTargets lists the Brewfiles a stray can go to, with the profiles that install each one,
// so picking a Brewfile reads as picking which machines get the package.
func (c *cli) printTargets(s *app.Session, comps []*manifest.Component, targets []strayTarget) {
	fileW, titleW := 0, 0
	for _, comp := range comps {
		fileW = max(fileW, len(brewfileLabel(comp.Brewfile)))
		titleW = max(titleW, len(comp.Name()))
	}
	for i, comp := range comps {
		who := "no profile"
		if len(targets[i].Profiles) > 0 {
			who = strings.Join(targets[i].Profiles, ", ")
		}
		if !targets[i].Here {
			who += fmt.Sprintf(" (not on %s)", s.Host)
		}
		fmt.Fprintf(c.out, "  %-*d %-*s  %-*s  → %s\n", targetPad, i+1, fileW, brewfileLabel(comp.Brewfile), titleW, comp.Name(), who)
	}
}

// strayTarget is a Brewfile a stray can go to: the profiles that install it, and whether this
// machine uses it.
type strayTarget struct {
	File     string
	Profiles []string
	Here     bool
}

func strayTargets(s *app.Session, sel app.Selection, comps []*manifest.Component) []strayTarget {
	profiles, err := s.Manifest.ProfilesOf(s.Platform)
	if err != nil {
		profiles = nil // a broken profile only costs the hints; validate reports it
	}
	here := map[string]bool{}
	if res, err := s.Manifest.Resolve(s.Platform, sel.Picked); err == nil {
		for _, id := range res.Order {
			here[id] = true
		}
	}
	targets := make([]strayTarget, 0, len(comps))
	for _, comp := range comps {
		targets = append(targets, strayTarget{File: comp.Brewfile, Profiles: profiles[comp.ID], Here: here[comp.ID]})
	}
	return targets
}

// brewfileLabel shortens brew/dev.Brewfile to dev.
func brewfileLabel(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".Brewfile")
}

// askStray reads one answer, asking again until it is valid; ok is false when input ends.
func (c *cli) askStray(in *bufio.Reader, prompt string, brewfiles int) (answer string, all, ok bool) {
	for {
		fmt.Fprint(c.out, prompt)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(c.out)
			return "", false, false
		}
		answer, all = strings.CutSuffix(strings.TrimSpace(line), "*")
		if validStrayAnswer(answer, brewfiles) {
			return answer, all, true
		}
		fmt.Fprintf(c.out, "  type a number from 1 to %d, i, or just enter\n", brewfiles)
	}
}

// validStrayAnswer accepts a Brewfile number, i, or nothing.
func validStrayAnswer(answer string, brewfiles int) bool {
	if answer == "" || answer == "i" {
		return true
	}
	n, err := strconv.Atoi(answer)
	return err == nil && n >= 1 && n <= brewfiles
}

// pickFiles shows the changes and returns those to commit.
func (c *cli) pickFiles(changes []syncer.Change, in *bufio.Reader, yes bool) []string {
	if len(changes) == 0 {
		fmt.Fprintln(c.out, "no local changes")
		return nil
	}
	fmt.Fprintln(c.out, "local changes:")
	all := make([]string, 0, len(changes))
	for i, ch := range changes {
		what := ch.Path
		if ch.From != "" {
			what = ch.From + " → " + ch.Path
		}
		fmt.Fprintf(c.out, "  [%d] %-8s %s\n", i+1, ch.State(), what)
		all = append(all, ch.Path)
	}
	if yes {
		return all
	}
	fmt.Fprint(c.out, "commit which? (enter = all, none, or numbers like 1 3): ")
	line, _ := in.ReadString('\n')
	answer := strings.TrimSpace(line)
	switch answer {
	case "", "all":
		return all
	case "none", "n":
		return nil
	}
	var picked []string
	for _, f := range strings.Fields(answer) {
		if n, err := strconv.Atoi(f); err == nil && n >= 1 && n <= len(all) {
			picked = append(picked, all[n-1])
		}
	}
	return picked
}

// conflictFix is how to finish a pull that rigger aborted on a conflict.
func conflictFix(dir string) string {
	return fmt.Sprintf("  git -C %s pull --rebase\n"+
		"  fix the conflicting files, then git -C %s add <file> && git -C %s rebase --continue\n"+
		"  rigger sync", dir, dir, dir)
}
