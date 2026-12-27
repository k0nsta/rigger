// Package syncer moves local changes of a setup repo to its remote and pulls other machines'
// changes, without ever committing credentials or leaving conflict markers in live configs.
package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/jsonkeys"
	"github.com/k0nsta/rigger/internal/sh"
)

// Change is one changed path in the setup repo.
type Change struct {
	Path string
	// Code is git's two-letter porcelain status, e.g. " M", "??".
	Code string
	// From is a rename's or copy's original path.
	From string
}

// staged reports whether the change is all in the index already (e.g. a `git rm`, "D "),
// so there is nothing in the worktree to stage.
func (c Change) staged() bool { return c.Code[0] != ' ' && c.Code[0] != '?' && c.Code[1] == ' ' }

// State says in words what happened to the path: new, changed, deleted, renamed, copied or
// conflict (an unfinished merge).
func (c Change) State() string {
	x, y := c.Code[0], c.Code[1]
	switch {
	case c.Code == "??":
		return "new"
	case x == 'U' || y == 'U' || c.Code == "AA" || c.Code == "DD":
		return "conflict"
	case x == 'R':
		return "renamed"
	case x == 'C':
		return "copied"
	case x == 'D' || y == 'D':
		return "deleted"
	case x == 'A':
		return "new"
	}
	return "changed"
}

// ListPaths names up to three paths and counts the rest.
func ListPaths(paths []string) string {
	if len(paths) <= 3 {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:3], ", "), len(paths)-3)
}

// gitReason says in one line why git failed. It is git's first `fatal:` or `error:` line
// without the prefix, plus the cause git printed just before that generic line (an ssh
// refusal, a rejected ref), or the files a line ending in ":" lists. Without such a line it
// is the last line that is not a hint.
func gitReason(out string) string {
	var lines []string
	for _, l := range sh.Lines(out) {
		if !strings.HasPrefix(l, "hint:") {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return "no output"
	}
	at := -1
	for i, l := range lines {
		if gitError(l) {
			at = i
			break
		}
	}
	if at < 0 {
		return lines[len(lines)-1]
	}
	reason := strings.TrimPrefix(strings.TrimPrefix(lines[at], "fatal: "), "error: ")
	if strings.HasSuffix(reason, ":") {
		var listed []string
		for _, l := range lines[at+1:] {
			if gitError(l) || strings.HasPrefix(l, "Please ") || strings.HasPrefix(l, "Aborting") {
				break
			}
			listed = append(listed, l)
		}
		return strings.TrimSpace(reason + " " + ListPaths(listed))
	}
	if at > 0 && !gitProgress(lines[at-1]) {
		return lines[at-1] + " (" + reason + ")"
	}
	return reason
}

func gitError(line string) bool {
	return strings.HasPrefix(line, "fatal: ") || strings.HasPrefix(line, "error: ")
}

// gitProgress reports a line git prints on its way, not about a failure.
func gitProgress(line string) bool {
	for _, p := range []string{"Cloning into", "To ", "From ", "remote: Enumerating", "remote: Counting", "remote: Compressing", "remote: Total"} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

// Syncer runs git in the setup repo.
type Syncer struct {
	Repo      string
	Runner    Runner
	Overrides map[string]map[string]any
	// NetTimeout bounds a pull or push (default 90s): long enough to approve an SSH key in an
	// SSH agent, short enough that a dead network does not hang sync.
	NetTimeout time.Duration
}

// ErrNoAnswer means a pull or push got no answer from the remote in time.
var ErrNoAnswer = errors.New("no answer from the remote")

// ErrRebaseInProgress means another git rebase must be completed before syncing.
var ErrRebaseInProgress = errors.New("rebase in progress")

// netGit runs a git command that talks to the remote. ssh runs in batch mode, so a passphrase
// or host-key question fails at once instead of waiting for a terminal rigger does not have;
// a configured core.sshCommand or GIT_SSH_COMMAND is left alone.
func (s *Syncer) netGit(ctx context.Context, args ...string) (sh.Result, error) {
	timeout := s.NetTimeout
	if timeout == 0 {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := sh.Cmd{Path: "git", Args: append([]string{"-C", s.Repo}, args...)}
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		if res, err := s.git(ctx, "config", "--get", "core.sshCommand"); err == nil && strings.TrimSpace(res.Output) == "" {
			c.Env = []string{"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=15"}
		}
	}
	res, err := s.Runner.Run(ctx, c)
	if errors.Is(err, context.DeadlineExceeded) {
		return res, fmt.Errorf("git %s: %w after %s: check the network, or approve the SSH key if your SSH agent is asking; `git -C %s %s` shows what it waits for",
			args[0], ErrNoAnswer, timeout, s.Repo, args[0])
	}
	return res, err
}

func (s *Syncer) git(ctx context.Context, args ...string) (sh.Result, error) {
	return s.Runner.Run(ctx, sh.Cmd{Path: "git", Args: append([]string{"-C", s.Repo}, args...)})
}

func (s *Syncer) mustGit(ctx context.Context, args ...string) (string, error) {
	res, err := s.git(ctx, args...)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", fmt.Errorf("git %s failed: %s", args[0], gitReason(res.Output))
	}
	return res.Output, nil
}

// gitPaths runs a git command that prints NUL-separated paths (-z) and returns them. stdout is
// read on its own: a warning git writes to stderr has no NUL and would fuse with a path.
func (s *Syncer) gitPaths(ctx context.Context, args ...string) ([]string, error) {
	res, err := s.Runner.Run(ctx, sh.Cmd{Path: "git", Args: append([]string{"-C", s.Repo}, args...), SplitStdout: true})
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("git %s failed: %s", args[0], strings.TrimSpace(res.Output))
	}
	return nulSplit(res.Stdout), nil
}

// Changes lists modified, added, deleted and untracked (not ignored) paths.
func (s *Syncer) Changes(ctx context.Context) ([]Change, error) {
	entries, err := s.gitPaths(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var changes []Change
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		ch := Change{Path: e[3:], Code: e[:2]}
		if (ch.Code[0] == 'R' || ch.Code[0] == 'C') && i+1 < len(entries) {
			i++ // the original path of a rename follows
			ch.From = entries[i]
		}
		changes = append(changes, ch)
	}
	return changes, nil
}

// RestatOwned refreshes git's index stat for owned paths whose clean contents equal HEAD.
func (s *Syncer) RestatOwned(ctx context.Context, paths []string) error {
	for _, path := range paths {
		if _, err := os.Stat(filepath.Join(s.Repo, filepath.FromSlash(path))); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		clean, err := s.mustGit(ctx, "hash-object", "--path", path, path)
		if err != nil {
			return err
		}
		head, err := s.mustGit(ctx, "rev-parse", "HEAD:"+path)
		if err != nil {
			continue
		}
		if strings.TrimSpace(clean) == strings.TrimSpace(head) {
			if _, err := s.mustGit(ctx, "add", "--", path); err != nil {
				return err
			}
		}
	}
	return nil
}

// HomePathWarnings reports changed link sources that replace a tilde home path with this
// machine's absolute home path. A newly added absolute path is not enough to trigger it.
func (s *Syncer) HomePathWarnings(ctx context.Context, changes []Change, linkSources []string, home string) ([]string, error) {
	linked := make(map[string]bool, len(linkSources))
	for _, path := range linkSources {
		linked[filepath.ToSlash(filepath.Clean(path))] = true
	}
	home = filepath.Clean(home)
	var warnings []string
	for _, change := range changes {
		path := filepath.ToSlash(filepath.Clean(change.Path))
		isLinked := linked[path]
		if !isLinked {
			for source := range linked {
				if strings.HasPrefix(path, source+"/") {
					isLinked = true
					break
				}
			}
		}
		if !isLinked {
			continue
		}
		res, err := s.git(ctx, "diff", "--no-ext-diff", "--no-color", "HEAD", "--", change.Path)
		if err != nil {
			return nil, err
		}
		if res.Code != 0 {
			return nil, fmt.Errorf("git diff failed for %s: %s", change.Path, strings.TrimSpace(res.Output))
		}
		var removed []string
		for _, line := range strings.Split(res.Output, "\n") {
			if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") || len(line) == 0 {
				continue
			}
			switch line[0] {
			case '-':
				if strings.Contains(line, "~/") {
					removed = append(removed, line[1:])
				}
			case '+':
				if len(removed) == 0 || !strings.Contains(line, home) {
					continue
				}
				oldPath := homeTildePath(removed[0])
				warnings = append(warnings, fmt.Sprintf("%s: replaces %s with this machine's home path", change.Path, oldPath))
				removed = nil
			}
		}
	}
	return warnings, nil
}

func homeTildePath(line string) string {
	start := strings.Index(line, "~/")
	if start < 0 {
		return "~/…"
	}
	path := line[start:]
	if end := strings.IndexAny(path, "\\\"'` \t)"); end >= 0 {
		path = path[:end]
	}
	if path == "~/" {
		return "~/…"
	}
	return path
}

// credentialPaths are file names that must never be committed.
var credentialPaths = regexp.MustCompile(`(^|/)(\.credentials\.json|id_(rsa|ed25519|ecdsa)|.*\.pem|.*\.p12|.*\.key|secrets\.env|\.netrc|\.pgpass)$`)

// credentialContent are tell-tale secret patterns for the built-in gate.
var credentialContent = regexp.MustCompile(`(?m)oauth_token:\s*\S+|-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(ghp|gho|ghs|github_pat)_[A-Za-z0-9_]{20,}|\bsk-[A-Za-z0-9_-]{20,}|\bxox[abp]-[A-Za-z0-9-]{10,}|\b\d{8,10}:AA[A-Za-z0-9_-]{30,}`)

// ErrLeak means the gate found a credential in the staged files.
var ErrLeak = errors.New("possible credential staged")

// LeakError identifies a finding without retaining the matched credential text.
type LeakError struct{ File, Rule string }

func (e *LeakError) Error() string {
	return fmt.Sprintf("%s: possible credential staged (%s)", e.File, e.Rule)
}
func (e *LeakError) Unwrap() error { return ErrLeak }

// Commit commits exactly files, as they are in the worktree, after the credential gate, and
// returns the ones it committed. A file that no longer has a change (another session committed
// or reverted it after the list was shown) is skipped; with none left Commit does nothing. A
// change already staged (a `git rm`, a `git mv`) is committed as staged; a staged change that is
// not in files stays staged and out of the commit. On a gate hit what Commit staged is unstaged
// again and nothing is committed.
func (s *Syncer) Commit(ctx context.Context, host string, files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	changes, err := s.Changes(ctx)
	if err != nil {
		return nil, err
	}
	byPath := map[string]Change{}
	for _, c := range changes {
		byPath[c.Path] = c
	}
	var add, picked []string
	for _, f := range files {
		c, ok := byPath[f]
		if !ok {
			continue
		}
		picked = append(picked, f)
		// `git add` of a staged deletion matches nothing in the worktree or the index and fails
		if !c.staged() {
			add = append(add, f)
		}
	}
	if len(picked) == 0 {
		return nil, nil
	}
	if len(add) > 0 {
		if _, err := s.mustGit(ctx, append([]string{"add", "-A", "--"}, add...)...); err != nil {
			return nil, err
		}
	}
	// Clean filters can turn a worktree edit into an index blob identical to HEAD.
	filtered := picked[:0]
	var commit []string
	for _, f := range picked {
		res, err := s.git(ctx, "diff", "--cached", "--quiet", "HEAD", "--", f)
		if err != nil {
			return nil, err
		}
		if res.Code == 1 {
			filtered = append(filtered, f)
			commit = append(commit, f)
			if c, ok := byPath[f]; ok && c.From != "" {
				commit = append(commit, c.From)
			}
		} else if res.Code != 0 {
			return nil, fmt.Errorf("git diff --cached %s failed: %s", f, gitReason(res.Output))
		}
	}
	picked = filtered
	if len(picked) == 0 {
		return nil, nil
	}
	if err := s.gate(ctx, picked); err != nil {
		if len(add) > 0 {
			_, _ = s.git(ctx, append([]string{"reset", "-q", "--"}, add...)...)
		}
		return nil, err
	}
	if err := s.gateOwnedKeys(ctx, picked); err != nil {
		if len(add) > 0 {
			_, _ = s.git(ctx, append([]string{"reset", "-q", "--"}, add...)...)
		}
		return nil, err
	}
	msg := fmt.Sprintf("sync(%s): %s", host, summarize(picked))
	// with paths, commit takes only them: other staged changes stay staged
	if _, err := s.mustGit(ctx, append([]string{"commit", "-q", "-m", msg, "--"}, commit...)...); err != nil {
		return nil, err
	}
	return picked, nil
}

func (s *Syncer) gateOwnedKeys(ctx context.Context, files []string) error {
	for _, file := range files {
		keys := s.Overrides[filepath.ToSlash(file)]
		if len(keys) == 0 {
			continue
		}
		head, err := s.mustGit(ctx, "show", "HEAD:"+file)
		if err != nil {
			continue
		}
		staged, err := s.mustGit(ctx, "show", ":"+file)
		if err != nil {
			continue
		}
		for key := range keys {
			a, af, ae := jsonkeys.Get([]byte(head), key)
			b, bf, be := jsonkeys.Get([]byte(staged), key)
			if ae != nil || be != nil || af != bf {
				return fmt.Errorf("%s: staged owned key %q differs from HEAD", file, key)
			}
			if af {
				var av, bv any
				if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil || !reflect.DeepEqual(av, bv) {
					return fmt.Errorf("%s: staged owned key %q differs from HEAD", file, key)
				}
			}
		}
	}
	return nil
}

func summarize(files []string) string {
	if len(files) <= 3 {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(files[:2], ", "), len(files)-2)
}

// gate refuses credentials: gitleaks on the staged diff when installed, plus a built-in check.
func (s *Syncer) gate(ctx context.Context, files []string) error {
	for _, f := range files {
		if credentialPaths.MatchString(f) {
			return &LeakError{File: f, Rule: "credential-path"}
		}
		data, err := os.ReadFile(filepath.Join(s.Repo, f))
		if err != nil {
			continue // deleted files carry nothing new
		}
		if m := credentialContent.Find(data); m != nil {
			_ = m
			return &LeakError{File: f, Rule: "credential-content"}
		}
	}
	res, err := s.Runner.Run(ctx, sh.Cmd{Script: "command -v gitleaks"})
	if err != nil || res.Code != 0 {
		return nil //nolint:nilerr // gitleaks is optional
	}
	scan, err := s.Runner.Run(ctx, sh.Cmd{Path: "gitleaks", Args: []string{"git", "--pre-commit", "--staged", "--no-banner", "--redact", "--report-format", "json", "--report-path", "-", s.Repo}, SplitStdout: true})
	if err != nil {
		return err
	}
	if scan.Code != 0 {
		var findings []struct {
			File   string `json:"File"`
			RuleID string `json:"RuleID"`
		}
		if json.Unmarshal([]byte(scan.Stdout), &findings) == nil && len(findings) > 0 {
			return &LeakError{File: findings[0].File, Rule: findings[0].RuleID}
		}
		return &LeakError{Rule: "gitleaks"}
	}
	return nil
}

// ErrConflict means pull --rebase hit a conflict and was aborted.
var ErrConflict = errors.New("pull hit a conflict")

// ConflictError is a pull --rebase that hit a conflict in Files and was aborted: local commits
// are kept, the checkout is as it was before the pull.
type ConflictError struct {
	Files []string
}

func (e *ConflictError) Error() string {
	in := ""
	if len(e.Files) > 0 {
		in = " in " + ListPaths(e.Files)
	}
	return fmt.Sprintf("pull hit a conflict%s; rigger aborted the rebase: your commits stay local, nothing else changed", in)
}

// Unwrap lets errors.Is match ErrConflict.
func (e *ConflictError) Unwrap() error { return ErrConflict }

// ErrUncommitted means tracked files have changes that were not committed and the remote
// changed the same files, so the pull cannot set them aside and put them back safely.
var ErrUncommitted = errors.New("local changes were not committed")

// UncommittedError names the files left out of the sync commit that the remote changed too.
type UncommittedError struct {
	Files []string
}

func (e *UncommittedError) Error() string {
	return fmt.Sprintf("%d file(s) you left out of the commit changed on the remote too (%s): sync stops so your edit and the other machine's never mix",
		len(e.Files), ListPaths(e.Files))
}

// Unwrap lets errors.Is match ErrUncommitted.
func (e *UncommittedError) Unwrap() error { return ErrUncommitted }

// Pull rebases local commits onto the remote; a conflict is aborted so live linked configs
// never see conflict markers. Tracked changes left out of the commit are set aside and put
// back (autostash) only when the remote did not change those files, so putting them back
// cannot conflict; otherwise the pull stops before touching anything.
func (s *Syncer) Pull(ctx context.Context) error {
	dirty, err := s.gitPaths(ctx, "diff", "--name-only", "-z", "HEAD")
	if err != nil {
		return err
	}
	stash := "--no-autostash"
	if len(dirty) > 0 {
		both, err := s.changedUpstream(ctx, dirty)
		if err != nil {
			return err
		}
		if len(both) > 0 {
			return &UncommittedError{Files: both}
		}
		stash = "--autostash"
	}
	res, err := s.netGit(ctx, "pull", "--rebase", stash)
	if err != nil {
		return err
	}
	if res.Code == 0 {
		return nil
	}
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(s.Repo, ".git", dir)); err != nil {
			continue
		}
		var files []string
		if paths, err := s.gitPaths(ctx, "diff", "--name-only", "-z", "--diff-filter=U"); err == nil {
			files = paths
		}
		_, _ = s.git(ctx, "rebase", "--abort")
		return &ConflictError{Files: files}
	}
	return fmt.Errorf("could not pull: %s", gitReason(res.Output))
}

// changedUpstream fetches and returns the files of dirty that the upstream changed since the
// common ancestor with HEAD.
func (s *Syncer) changedUpstream(ctx context.Context, dirty []string) ([]string, error) {
	res, err := s.netGit(ctx, "fetch", "-q")
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("could not fetch: %s", gitReason(res.Output))
	}
	paths, err := s.gitPaths(ctx, "diff", "--name-only", "-z", "HEAD...@{u}")
	if err != nil {
		return nil, err
	}
	remote := map[string]bool{}
	for _, f := range paths {
		remote[f] = true
	}
	var both []string
	for _, f := range dirty {
		if remote[f] {
			both = append(both, f)
		}
	}
	return both, nil
}

// Fetch updates the remote-tracking branch without touching the checkout.
func (s *Syncer) Fetch(ctx context.Context) error {
	res, err := s.netGit(ctx, "fetch", "-q")
	if err != nil {
		return err
	}
	if res.Code != 0 {
		return fmt.Errorf("could not fetch: %s", gitReason(res.Output))
	}
	return nil
}

// nulSplit splits git's -z output into paths, unquoted.
func nulSplit(out string) []string {
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// UpstreamFile returns path as it is on the upstream branch after the last fetch; ok is false
// when there is no upstream or the file is not there.
func (s *Syncer) UpstreamFile(ctx context.Context, path string) (data []byte, ok bool) {
	return s.show(ctx, "@{u}", path)
}

// BaseFile returns path as it was where this checkout and the upstream last agreed (their
// merge base); ok is false without an upstream or when the file was not there.
func (s *Syncer) BaseFile(ctx context.Context, path string) (data []byte, ok bool) {
	res, err := s.Runner.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", s.Repo, "merge-base", "HEAD", "@{u}"}, SplitStdout: true})
	if err != nil || res.Code != 0 {
		return nil, false
	}
	return s.show(ctx, strings.TrimSpace(res.Stdout), path)
}

func (s *Syncer) show(ctx context.Context, rev, path string) ([]byte, bool) {
	res, err := s.Runner.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", s.Repo, "show", rev + ":" + path}, SplitStdout: true})
	if err != nil || res.Code != 0 {
		return nil, false
	}
	return []byte(res.Stdout), true
}

// Discard drops the local changes to files: a tracked file goes back to HEAD (index and
// worktree), an untracked one is removed. Directories left empty are removed too, so the repo
// does not keep a dir no component uses.
func (s *Syncer) Discard(ctx context.Context, changes []Change) error {
	var tracked []string
	for _, c := range changes {
		if c.Code == "??" {
			if err := os.Remove(filepath.Join(s.Repo, c.Path)); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		tracked = append(tracked, c.Path)
		if c.From != "" {
			tracked = append(tracked, c.From)
		}
	}
	if len(tracked) > 0 {
		if _, err := s.mustGit(ctx, append([]string{"restore", "--source=HEAD", "--staged", "--worktree", "--"}, tracked...)...); err != nil {
			return err
		}
	}
	for _, c := range changes {
		s.pruneEmptyDirs(filepath.Dir(c.Path))
	}
	return nil
}

// pruneEmptyDirs removes dir (repo-relative) and its parents while they are empty.
func (s *Syncer) pruneEmptyDirs(dir string) {
	for dir != "." && dir != "" && dir != string(filepath.Separator) {
		if err := os.Remove(filepath.Join(s.Repo, dir)); err != nil {
			return // not empty, or gone
		}
		dir = filepath.Dir(dir)
	}
}

// Push publishes local commits.
func (s *Syncer) Push(ctx context.Context) error {
	res, err := s.netGit(ctx, "push", "-q")
	if err != nil {
		return err
	}
	if res.Code != 0 {
		return fmt.Errorf("could not push: %s", gitReason(res.Output))
	}
	return nil
}

// Ahead counts local commits not on the upstream (0 when there is no upstream).
func (s *Syncer) Ahead(ctx context.Context) int {
	res, err := s.git(ctx, "rev-list", "--count", "@{u}..HEAD")
	if err != nil || res.Code != 0 {
		return 0
	}
	n := 0
	_, _ = fmt.Sscanf(strings.TrimSpace(res.Output), "%d", &n)
	return n
}

// Stray is a Homebrew package installed here but listed in no Brewfile.
type Stray struct {
	Kind string // brew or cask
	Name string
	Desc string // Homebrew's one-line description, when known
}

// packageName matches a formula or cask name, optionally tap-qualified.
var packageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._+-]*(/[A-Za-z0-9][A-Za-z0-9@._+-]*)*$`)

// Strays lists `brew leaves` and installed casks that no Brewfile mentions and ignore does not cover.
func Strays(ctx context.Context, r Runner, brewfiles []action.Brew, ignore []string) ([]Stray, error) {
	known := map[string]bool{}
	for _, b := range brewfiles {
		for _, p := range b.Packages {
			known[p.Kind+":"+p.Short()] = true
		}
	}
	for _, i := range ignore {
		short := i[strings.LastIndex(i, "/")+1:] // a tap cask is ignored by its full token
		known["brew:"+short], known["cask:"+short] = true, true
	}
	var out []Stray
	for _, q := range []struct {
		kind string
		args []string
	}{
		{action.KindBrew, []string{"leaves", "--installed-on-request"}},
		{action.KindCask, []string{"list", "--cask", "-1"}},
	} {
		res, err := r.Run(ctx, sh.Cmd{Path: "brew", Args: q.args})
		if err != nil {
			return nil, err
		}
		if res.Code != 0 {
			return nil, fmt.Errorf("brew %s failed: %s", q.args[0], strings.TrimSpace(res.Output))
		}
		for _, name := range sh.Lines(res.Output) {
			if !packageName.MatchString(name) {
				continue // brew progress such as "==> Downloading Homebrew API data"
			}
			short := name[strings.LastIndex(name, "/")+1:]
			if !known[q.kind+":"+short] {
				out = append(out, Stray{Kind: q.kind, Name: name})
			}
		}
	}
	withTaps(ctx, r, out)
	sort.Slice(out, func(i, j int) bool { return out[i].Kind+out[i].Name < out[j].Kind+out[j].Name })
	describe(ctx, r, out)
	return out, nil
}

// withTaps gives a cask from a third-party tap its full token from the install receipt:
// `brew list --cask` prints only `goreleaser`, which no Brewfile on a fresh machine can install
// without `goreleaser/tap/`. The receipt needs no tap trust, unlike `brew info`.
func withTaps(ctx context.Context, r Runner, strays []Stray) {
	var caskroom string
	for i := range strays {
		if strays[i].Kind != action.KindCask || strings.Contains(strays[i].Name, "/") {
			continue
		}
		if caskroom == "" {
			res, err := r.Run(ctx, sh.Cmd{Path: "brew", Args: []string{"--caskroom"}})
			if err != nil || res.Code != 0 {
				return
			}
			lines := sh.Lines(res.Output)
			if len(lines) == 0 {
				return
			}
			caskroom = lines[len(lines)-1]
		}
		data, err := os.ReadFile(filepath.Join(caskroom, strays[i].Name, ".metadata", "INSTALL_RECEIPT.json"))
		if err != nil {
			continue
		}
		var receipt struct {
			Source struct {
				Tap string `json:"tap"`
			} `json:"source"`
		}
		if json.Unmarshal(data, &receipt) != nil {
			continue
		}
		if tap := receipt.Source.Tap; tap != "" && tap != "homebrew/cask" && packageName.MatchString(tap) {
			strays[i].Name = tap + "/" + strays[i].Name
		}
	}
}

// describe fills Desc from `brew info`; descriptions are a nicety, so failures leave them empty.
func describe(ctx context.Context, r Runner, strays []Stray) {
	for _, q := range []struct{ kind, flag string }{{action.KindBrew, "--formula"}, {action.KindCask, "--cask"}} {
		var names []string
		for _, st := range strays {
			if st.Kind == q.kind {
				names = append(names, st.Name)
			}
		}
		if len(names) == 0 {
			continue
		}
		res, err := r.Run(ctx, sh.Cmd{Path: "brew", Args: append([]string{"info", "--json=v2", q.flag}, names...)})
		if err != nil || res.Code != 0 {
			continue
		}
		var info struct {
			Formulae []struct {
				Name     string `json:"name"`
				FullName string `json:"full_name"`
				Desc     string `json:"desc"`
			} `json:"formulae"`
			Casks []struct {
				Token     string `json:"token"`
				FullToken string `json:"full_token"`
				Desc      string `json:"desc"`
			} `json:"casks"`
		}
		if json.Unmarshal([]byte(res.Output), &info) != nil {
			continue
		}
		descs := map[string]string{}
		for _, f := range info.Formulae {
			descs[f.Name], descs[f.FullName] = f.Desc, f.Desc
		}
		for _, c := range info.Casks {
			descs[c.Token], descs[c.FullToken] = c.Desc, c.Desc
		}
		for i := range strays {
			if strays[i].Kind == q.kind {
				strays[i].Desc = descs[strays[i].Name]
			}
		}
	}
}

// AddToBrewfile appends a package line to a Brewfile, under its description as a comment.
func AddToBrewfile(path string, st Stray) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		data = append(data, '\n')
	}
	if st.Desc != "" {
		data = append(data, "# "+st.Desc+"\n"...)
	}
	data = append(data, fmt.Sprintf("%s %q\n", st.Kind, st.Name)...)
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, info.Mode().Perm())
}
