package syncer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/syncer/mocks"
	"github.com/k0nsta/rigger/internal/testutil"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return string(out)
}

// machines makes a bare remote with one commit and two clones of it ("two machines").
func machines(t *testing.T) (a, b *Syncer) {
	t.Helper()
	seed := testutil.Tree(t, map[string]string{"manifest.yaml": "version: 1\n", "zsh/.zshrc": "one\n"})
	git(t, seed, "init", "-q", "-b", "main")
	git(t, seed, "add", ".")
	git(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	remote := filepath.Join(t.TempDir(), "remote.git")
	git(t, "", "clone", "-q", "--bare", seed, remote)

	clone := func(name string) *Syncer {
		dir := filepath.Join(t.TempDir(), name)
		git(t, "", "clone", "-q", remote, dir)
		git(t, dir, "config", "user.name", name)
		git(t, dir, "config", "user.email", name+"@example.com")
		git(t, dir, "config", "pull.rebase", "true")
		return &Syncer{Repo: dir, Runner: sh.NewExec(t.TempDir())}
	}
	return clone("a"), clone("b")
}

func TestChanges(t *testing.T) {
	ctx := context.Background()
	a, _ := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "two\n")
	testutil.WriteFile(t, filepath.Join(a.Repo, "hosts", "a.yaml"), "profile: x\n")
	changes, err := a.Changes(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []Change{{Path: "zsh/.zshrc", Code: " M"}, {Path: "hosts/a.yaml", Code: "??"}}, changes)
}

func TestChangeState(t *testing.T) {
	for code, want := range map[string]string{
		" M": "changed", "M ": "changed", "MM": "changed", " T": "changed",
		"??": "new", "A ": "new", "AM": "new",
		" D": "deleted", "D ": "deleted", "MD": "deleted",
		"R ": "renamed", "RM": "renamed", "C ": "copied",
		"UU": "conflict", "AA": "conflict", "DD": "conflict", "DU": "conflict",
	} {
		assert.Equal(t, want, Change{Path: "x", Code: code}.State(), "code %q", code)
	}
}

func TestListPaths(t *testing.T) {
	assert.Equal(t, "a, b, c", ListPaths([]string{"a", "b", "c"}))
	assert.Equal(t, "a, b, c and 2 more", ListPaths([]string{"a", "b", "c", "d", "e"}))
	assert.Equal(t, "6 file(s) you left out of the commit changed on the remote too (a, b, c and 3 more): sync stops so your edit and the other machine's never mix",
		(&UncommittedError{Files: []string{"a", "b", "c", "d", "e", "f"}}).Error())
}

func TestGitReason(t *testing.T) {
	for name, tc := range map[string]struct{ out, want string }{
		"ssh refused": {
			"git@example.com: Permission denied (publickey).\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\n",
			"git@example.com: Permission denied (publickey). (Could not read from remote repository.)",
		},
		"push rejected": {
			"To example.com:you/setup.git\n ! [rejected]        main -> main (fetch first)\nerror: failed to push some refs to 'example.com:you/setup.git'\nhint: Updates were rejected because the remote contains work\n",
			"! [rejected]        main -> main (fetch first) (failed to push some refs to 'example.com:you/setup.git')",
		},
		"files listed": {
			"error: The following untracked working tree files would be overwritten by merge:\n\tnotes/a.txt\n\tnotes/b.txt\nPlease move or remove them before you merge.\nAborting\n",
			"The following untracked working tree files would be overwritten by merge: notes/a.txt, notes/b.txt",
		},
		"after progress": {"Cloning into 'x'...\nfatal: repository 'x' does not exist\n", "repository 'x' does not exist"},
		"no prefix":      {"something odd\nhint: try again\n", "something odd"},
		"empty":          {"", "no output"},
	} {
		assert.Equal(t, tc.want, gitReason(tc.out), name)
	}
}

func TestHomePathWarnings(t *testing.T) {
	ctx := context.Background()
	t.Run("swapped linked path", func(t *testing.T) {
		a, _ := machines(t)
		testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "config=~/Library/Tool\n")
		// Replace the tracked tilde path with its absolute equivalent.
		git(t, a.Repo, "checkout", "--", "zsh/.zshrc")
		testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "config=~/Library/Tool\n")
		git(t, a.Repo, "add", "zsh/.zshrc")
		git(t, a.Repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "tilde path")
		testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "config=/home/box/Library/Tool\n")
		changes, err := a.Changes(ctx)
		require.NoError(t, err)
		warnings, err := a.HomePathWarnings(ctx, changes, []string{"zsh/.zshrc"}, "/home/box")
		require.NoError(t, err)
		assert.Equal(t, []string{"zsh/.zshrc: replaces ~/Library/Tool with this machine's home path"}, warnings)
	})
	t.Run("file under linked directory", func(t *testing.T) {
		a, _ := machines(t)
		path := "zsh/nested/config"
		testutil.WriteFile(t, filepath.Join(a.Repo, path), "config=~/Library/Tool\n")
		git(t, a.Repo, "add", path)
		git(t, a.Repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "nested config")
		testutil.WriteFile(t, filepath.Join(a.Repo, path), "config=/home/box/Library/Tool\n")

		changes, err := a.Changes(ctx)
		require.NoError(t, err)
		warnings, err := a.HomePathWarnings(ctx, changes, []string{"zsh"}, "/home/box")
		require.NoError(t, err)
		assert.Equal(t, []string{"zsh/nested/config: replaces ~/Library/Tool with this machine's home path"}, warnings)
	})
	t.Run("added path alone and outside link", func(t *testing.T) {
		a, _ := machines(t)
		testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "config=/home/box/Library/Tool\n")
		testutil.WriteFile(t, filepath.Join(a.Repo, "other.txt"), "config=~/Library/Tool\nconfig=/home/box/Library/Tool\n")
		changes, err := a.Changes(ctx)
		require.NoError(t, err)
		warnings, err := a.HomePathWarnings(ctx, changes, []string{"zsh/.zshrc"}, "/home/box")
		require.NoError(t, err)
		assert.Empty(t, warnings)
	})
}

func TestCommitPushPullAcrossMachines(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "from a\n")
	testutil.WriteFile(t, filepath.Join(a.Repo, "hosts", "a.yaml"), "profile: x\n")
	testutil.WriteFile(t, filepath.Join(a.Repo, "scratch.txt"), "not picked\n")

	commit(t, a, "a", []string{"zsh/.zshrc", "hosts/a.yaml"})
	assert.Equal(t, 1, a.Ahead(ctx))
	require.NoError(t, a.Push(ctx))
	assert.Contains(t, git(t, a.Repo, "log", "-1", "--format=%s"), "sync(a): zsh/.zshrc, hosts/a.yaml")
	assert.Contains(t, git(t, a.Repo, "status", "--porcelain"), "?? scratch.txt", "only picked files are committed")

	require.NoError(t, b.Pull(ctx))
	assert.Equal(t, "from a\n", testutil.ReadFile(t, filepath.Join(b.Repo, "zsh", ".zshrc")))
	assert.FileExists(t, filepath.Join(b.Repo, "hosts", "a.yaml"))
}

func TestCommitTakesStagedChangesAsTheyAre(t *testing.T) {
	ctx := context.Background()
	a, _ := machines(t)
	for name, body := range map[string]string{"scripts/old.sh": "old\n", "scripts/ren.sh": "ren\n", "mm.txt": "base\n", "other.txt": "other\n"} {
		testutil.WriteFile(t, filepath.Join(a.Repo, name), body)
	}
	git(t, a.Repo, "add", ".")
	git(t, a.Repo, "commit", "-q", "-m", "files")

	// another session staged a delete, a rename and half an edit, plus a change sync is not given
	git(t, a.Repo, "rm", "-q", "scripts/old.sh")
	git(t, a.Repo, "mv", "scripts/ren.sh", "scripts/renamed.sh")
	testutil.WriteFile(t, filepath.Join(a.Repo, "mm.txt"), "base\nstaged\n")
	git(t, a.Repo, "add", "mm.txt")
	testutil.WriteFile(t, filepath.Join(a.Repo, "mm.txt"), "base\nstaged\nunstaged\n")
	testutil.WriteFile(t, filepath.Join(a.Repo, "other.txt"), "other, staged\n")
	git(t, a.Repo, "add", "other.txt")

	changes, err := a.Changes(ctx)
	require.NoError(t, err)
	assert.Contains(t, changes, Change{Path: "scripts/renamed.sh", Code: "R ", From: "scripts/ren.sh"})

	commit(t, a, "a", []string{"scripts/old.sh", "scripts/renamed.sh", "mm.txt"})

	committed := git(t, a.Repo, "show", "--name-status", "--format=", "HEAD")
	assert.Contains(t, committed, "D\tscripts/old.sh")
	assert.Contains(t, committed, "R100\tscripts/ren.sh\tscripts/renamed.sh")
	assert.Contains(t, committed, "M\tmm.txt")
	assert.NotContains(t, committed, "other.txt", "a staged change sync was not given stays out")
	assert.Equal(t, "base\nstaged\nunstaged\n", git(t, a.Repo, "show", "HEAD:mm.txt"), "the file as it is in the worktree")
	assert.Equal(t, "M  other.txt\n", git(t, a.Repo, "status", "--porcelain=v1"), "and it is still staged")
}

func TestPullConflictAborts(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "a edit\n")
	commit(t, a, "a", []string{"zsh/.zshrc"})
	require.NoError(t, a.Push(ctx))

	testutil.WriteFile(t, filepath.Join(b.Repo, "zsh", ".zshrc"), "b edit\n")
	commit(t, b, "b", []string{"zsh/.zshrc"})
	err := b.Pull(ctx)
	require.ErrorIs(t, err, ErrConflict)
	var conflict *ConflictError
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, []string{"zsh/.zshrc"}, conflict.Files)
	assert.Contains(t, err.Error(), "in zsh/.zshrc; rigger aborted the rebase: your commits stay local")
	assert.NotContains(t, err.Error(), "git rebase --skip", "git's own hints do not apply after the abort")
	assert.Equal(t, 1, b.Ahead(ctx), "b's commit is kept")
	assert.Equal(t, "b edit\n", testutil.ReadFile(t, filepath.Join(b.Repo, "zsh", ".zshrc")), "no conflict markers left")
	assert.NoDirExists(t, filepath.Join(b.Repo, ".git", "rebase-merge"))
}

func TestPullKeepsEditsLeftOutOfTheCommit(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "a edit\n")
	commit(t, a, "a", []string{"zsh/.zshrc"})
	require.NoError(t, a.Push(ctx))

	// b changed a file the remote did not touch and left it out of its commit: the pull sets
	// it aside, rebases and puts it back
	testutil.WriteFile(t, filepath.Join(b.Repo, "manifest.yaml"), "version: 1\n# b, not committed\n")
	testutil.WriteFile(t, filepath.Join(b.Repo, "scratch.txt"), "untracked\n")
	require.NoError(t, b.Pull(ctx))
	assert.Equal(t, "a edit\n", testutil.ReadFile(t, filepath.Join(b.Repo, "zsh", ".zshrc")), "the remote change arrived")
	assert.Equal(t, "version: 1\n# b, not committed\n", testutil.ReadFile(t, filepath.Join(b.Repo, "manifest.yaml")), "the edit is back, uncommitted")
	assert.Contains(t, git(t, b.Repo, "status", "--porcelain"), " M manifest.yaml")
	assert.Empty(t, git(t, b.Repo, "stash", "list"), "nothing left in the stash")
}

func TestPullStopsWhenTheRemoteChangedALeftOutFile(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "a edit\n")
	commit(t, a, "a", []string{"zsh/.zshrc"})
	require.NoError(t, a.Push(ctx))

	testutil.WriteFile(t, filepath.Join(b.Repo, "zsh", ".zshrc"), "b edit, not committed\n")
	testutil.WriteFile(t, filepath.Join(b.Repo, "manifest.yaml"), "version: 1\n# b, not committed\n")
	head := git(t, b.Repo, "rev-parse", "HEAD")
	err := b.Pull(ctx)
	require.ErrorIs(t, err, ErrUncommitted)
	var uncommitted *UncommittedError
	require.ErrorAs(t, err, &uncommitted)
	assert.Equal(t, []string{"zsh/.zshrc"}, uncommitted.Files, "only the file both sides changed")
	assert.Contains(t, err.Error(), "1 file(s) you left out of the commit changed on the remote too (zsh/.zshrc)")
	assert.Equal(t, head, git(t, b.Repo, "rev-parse", "HEAD"), "nothing rebased")
	assert.Equal(t, "b edit, not committed\n", testutil.ReadFile(t, filepath.Join(b.Repo, "zsh", ".zshrc")), "the edit is untouched")
}

// git quotes unusual names in plain output; the paths must match status's raw ones.
func TestPullNamesNonASCIIFilesAsTheyAre(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	name := "notes/café\tdraft.txt"
	testutil.WriteFile(t, filepath.Join(a.Repo, name), "one\n")
	commit(t, a, "a", []string{name})
	require.NoError(t, a.Push(ctx))
	require.NoError(t, b.Pull(ctx))
	testutil.WriteFile(t, filepath.Join(a.Repo, name), "a edit\n")
	commit(t, a, "a", []string{name})
	require.NoError(t, a.Push(ctx))

	testutil.WriteFile(t, filepath.Join(b.Repo, name), "b edit\n")
	var uncommitted *UncommittedError
	require.ErrorAs(t, b.Pull(ctx), &uncommitted)
	assert.Equal(t, []string{name}, uncommitted.Files)
	changes, err := b.Changes(ctx)
	require.NoError(t, err)
	assert.Equal(t, []Change{{Path: name, Code: " M"}}, changes, "the same spelling as Changes")
}

// A warning git prints on stderr (autocrlf here) must not swallow a path of the -z lists.
func TestPullSeesBothChangedFilesDespiteGitWarnings(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "a edit\n")
	commit(t, a, "a", []string{"zsh/.zshrc"})
	require.NoError(t, a.Push(ctx))

	git(t, b.Repo, "config", "core.autocrlf", "true")
	testutil.WriteFile(t, filepath.Join(b.Repo, "zsh", ".zshrc"), "b edit\n")
	require.Contains(t, git(t, b.Repo, "diff", "--name-only", "HEAD"), "warning:", "git warns on this setup")
	var uncommitted *UncommittedError
	require.ErrorAs(t, b.Pull(ctx), &uncommitted)
	assert.Equal(t, []string{"zsh/.zshrc"}, uncommitted.Files)
	changes, err := b.Changes(ctx)
	require.NoError(t, err)
	assert.Equal(t, []Change{{Path: "zsh/.zshrc", Code: " M"}}, changes)
}

func TestGateRefusesCredentials(t *testing.T) {
	ctx := context.Background()
	// fake tokens, split so secret scanners do not flag the source
	tests := map[string]string{
		"misc/gh/hosts.yml":        "github.com:\n    oauth_token: gho_" + "abcdefghijklmnopqrstuvwxyz0123456789\n",
		"claude/.credentials.json": "{}\n",
		"tool/config":              "token = \"sk-" + "abcdefghijklmnopqrstuvwxyz012345\"\n",
		"ralphex/config":           "notify_telegram_token = 1234567890:" + "AAabcdefghijklmnopqrstuvwxyz0123456\n",
	}
	for path, body := range tests {
		t.Run(path, func(t *testing.T) {
			a, _ := machines(t)
			testutil.WriteFile(t, filepath.Join(a.Repo, path), body)
			before := git(t, a.Repo, "rev-parse", "HEAD")
			_, err := a.Commit(ctx, "a", []string{path})
			require.ErrorIs(t, err, ErrLeak)
			var leak *LeakError
			require.ErrorAs(t, err, &leak)
			assert.Equal(t, path, leak.File)
			assert.NotContains(t, err.Error(), "abcdefghijklmnopqrstuvwxyz")
			assert.Equal(t, before, git(t, a.Repo, "rev-parse", "HEAD"), "nothing committed")
			assert.Empty(t, strings.TrimSpace(git(t, a.Repo, "diff", "--cached", "--name-only")), "unstaged again")
		})
	}
}

func TestGateParsesGitleaksJSONReportFromStdout(t *testing.T) {
	r := mocks.NewMockRunner(gomock.NewController(t))
	r.EXPECT().Run(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, c sh.Cmd) (sh.Result, error) {
		assert.Equal(t, "command -v gitleaks", c.String())
		return sh.Result{Code: 0}, nil
	})
	r.EXPECT().Run(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, c sh.Cmd) (sh.Result, error) {
		assert.Equal(t, "gitleaks", c.Path)
		assert.Contains(t, c.Args, "--report-path")
		assert.Contains(t, c.Args, "-")
		assert.True(t, c.SplitStdout)
		return sh.Result{
			Output: "gitleaks: scan complete\n",
			Stdout: `[{"File":"secrets.env","RuleID":"aws-access-token"}]`,
			Code:   1,
		}, nil
	})
	s := &Syncer{Repo: t.TempDir(), Runner: r}
	err := s.gate(context.Background(), nil)
	var leak *LeakError
	require.ErrorAs(t, err, &leak)
	assert.Equal(t, "secrets.env", leak.File)
	assert.Equal(t, "aws-access-token", leak.Rule)
}

// commit runs s.Commit, requires no error and returns what it committed.
func commit(t *testing.T, s *Syncer, host string, files []string) []string {
	t.Helper()
	committed, err := s.Commit(context.Background(), host, files)
	require.NoError(t, err)
	return committed
}

func TestCommitNothing(t *testing.T) {
	a, _ := machines(t)
	assert.Empty(t, commit(t, a, "a", nil))
	assert.Equal(t, 0, a.Ahead(context.Background()))
}

func TestCommitRejectsChangedOwnedKey(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{"settings.json": "{\"model\":\"shared\"}\n"})
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "add", "settings.json")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	sy := &Syncer{Repo: repo, Runner: sh.NewExec(t.TempDir()), Overrides: map[string]map[string]any{"settings.json": {"model": "opus"}}}
	testutil.WriteFile(t, filepath.Join(repo, "settings.json"), "{\"model\":\"half-written\"}\n")
	committed, err := sy.Commit(context.Background(), "box", []string{"settings.json"})
	assert.ErrorContains(t, err, "staged owned key \"model\" differs from HEAD")
	assert.Empty(t, committed)
}

// The picked files were committed by another session while sync's prompt was open.
func TestCommitSkipsFilesCommittedMeanwhile(t *testing.T) {
	t.Run("all of them", func(t *testing.T) {
		a, _ := machines(t)
		testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "edit\n")
		testutil.WriteFile(t, filepath.Join(a.Repo, "hosts", "a.yaml"), "profile: x\n")
		git(t, a.Repo, "add", ".")
		git(t, a.Repo, "commit", "-q", "-m", "by another session")
		before := git(t, a.Repo, "rev-parse", "HEAD")

		assert.Empty(t, commit(t, a, "a", []string{"zsh/.zshrc", "hosts/a.yaml"}))
		assert.Equal(t, before, git(t, a.Repo, "rev-parse", "HEAD"), "no commit made")
	})
	t.Run("some of them", func(t *testing.T) {
		a, _ := machines(t)
		testutil.WriteFile(t, filepath.Join(a.Repo, "hosts", "a.yaml"), "profile: x\n")
		git(t, a.Repo, "add", ".")
		git(t, a.Repo, "commit", "-q", "-m", "by another session")
		testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "still mine\n")

		assert.Equal(t, []string{"zsh/.zshrc"}, commit(t, a, "a", []string{"zsh/.zshrc", "hosts/a.yaml"}))
		assert.Equal(t, "sync(a): zsh/.zshrc\n", git(t, a.Repo, "log", "-1", "--format=%s"))
		assert.Equal(t, "zsh/.zshrc\n", git(t, a.Repo, "show", "--name-only", "--format=", "HEAD"))
	})
}

func TestDiscard(t *testing.T) {
	ctx := context.Background()
	a, _ := machines(t)
	testutil.WriteFile(t, filepath.Join(a.Repo, "zsh", ".zshrc"), "edited\n")
	testutil.WriteFile(t, filepath.Join(a.Repo, "staged.txt"), "staged new\n")
	git(t, a.Repo, "add", "staged.txt")
	testutil.WriteFile(t, filepath.Join(a.Repo, "layouts", "box", "new.json"), "{}\n")
	testutil.WriteFile(t, filepath.Join(a.Repo, "keep.txt"), "not discarded\n")

	changes, err := a.Changes(ctx)
	require.NoError(t, err)
	var drop []Change
	for _, c := range changes {
		if c.Path != "keep.txt" {
			drop = append(drop, c)
		}
	}
	require.Len(t, drop, 3)
	require.NoError(t, a.Discard(ctx, drop))

	assert.Equal(t, "one\n", testutil.ReadFile(t, filepath.Join(a.Repo, "zsh", ".zshrc")))
	assert.NoFileExists(t, filepath.Join(a.Repo, "staged.txt"))
	assert.NoFileExists(t, filepath.Join(a.Repo, "layouts", "box", "new.json"))
	assert.NoDirExists(t, filepath.Join(a.Repo, "layouts"), "dirs left empty go too")
	assert.Equal(t, "?? keep.txt\n", git(t, a.Repo, "status", "--porcelain=v1", "--untracked-files=all"))
}

func TestUpstreamFile(t *testing.T) {
	ctx := context.Background()
	a, b := machines(t)
	testutil.WriteFile(t, filepath.Join(b.Repo, "manifest.yaml"), "version: 1\n# from b\n")
	commit(t, b, "b", []string{"manifest.yaml"})
	require.NoError(t, b.Push(ctx))

	data, ok := a.UpstreamFile(ctx, "manifest.yaml")
	require.True(t, ok)
	assert.Equal(t, "version: 1\n", string(data), "before a fetch the upstream is the last one seen")
	require.NoError(t, a.Fetch(ctx))
	data, ok = a.UpstreamFile(ctx, "manifest.yaml")
	require.True(t, ok)
	assert.Equal(t, "version: 1\n# from b\n", string(data))
	assert.Equal(t, "version: 1\n", testutil.ReadFile(t, filepath.Join(a.Repo, "manifest.yaml")), "the checkout is untouched")

	_, ok = a.UpstreamFile(ctx, "missing.yaml")
	assert.False(t, ok)
	git(t, a.Repo, "branch", "--unset-upstream")
	_, ok = a.UpstreamFile(ctx, "manifest.yaml")
	assert.False(t, ok, "no upstream")
}

// caskroom fakes `brew --caskroom` with an install receipt naming each cask's tap.
func caskroom(t *testing.T, taps map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for token, tap := range taps {
		testutil.WriteFile(t, filepath.Join(dir, token, ".metadata", "INSTALL_RECEIPT.json"), `{"source":{"tap":"`+tap+`","path":"x"}}`)
	}
	return dir
}

func TestStrays(t *testing.T) {
	room := caskroom(t, map[string]string{"goreleaser": "goreleaser/tap", "steam": "homebrew/cask"})
	r := mocks.NewMockRunner(gomock.NewController(t))
	r.EXPECT().Run(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, c sh.Cmd) (sh.Result, error) {
		switch c.String() {
		case "brew leaves --installed-on-request":
			return sh.Result{Output: "\x1b[32m==>\x1b[0m \x1b[1mDownloading Homebrew API data\x1b[0m\ngit\nhttpie\nowner/apps/tool\nlocal-only\ngcc@14\n"}, nil
		case "brew list --cask -1":
			return sh.Result{Output: "slack\nsteam\ngoreleaser\nignored-tap-cask\n"}, nil
		case "brew --caskroom":
			return sh.Result{Output: room + "\n"}, nil
		case "brew info --json=v2 --cask goreleaser/tap/goreleaser steam":
			return sh.Result{Output: `{"formulae":[],"casks":[{"token":"goreleaser","full_token":"goreleaser/tap/goreleaser","desc":"Release engineering, simplified"},{"token":"steam","full_token":"steam","desc":"Video game platform"}]}`}, nil
		case "brew info --json=v2 --formula gcc@14 httpie":
			return sh.Result{Output: `{"formulae":[{"name":"httpie","full_name":"httpie","desc":"User-friendly cURL replacement"}],"casks":[]}`}, nil
		}
		t.Fatalf("unexpected %s", c)
		return sh.Result{}, nil
	}).Times(5)

	brewfiles := []action.Brew{{Packages: action.ParseBrewfile([]byte("brew \"git\"\nbrew \"owner/apps/tool\"\ncask \"slack\"\n"))}}
	strays, err := Strays(context.Background(), r, brewfiles, []string{"local-only", "other/tap/ignored-tap-cask"})
	require.NoError(t, err)
	assert.Equal(t, []Stray{
		{Kind: "brew", Name: "gcc@14"},
		{Kind: "brew", Name: "httpie", Desc: "User-friendly cURL replacement"},
		// a tap cask keeps its tap, so a fresh machine can install the Brewfile line
		{Kind: "cask", Name: "goreleaser/tap/goreleaser", Desc: "Release engineering, simplified"},
		{Kind: "cask", Name: "steam", Desc: "Video game platform"},
	}, strays)
}

func TestStraysWithoutBrewInfo(t *testing.T) {
	room := caskroom(t, map[string]string{"agr": "k0nsta/apps"})
	r := mocks.NewMockRunner(gomock.NewController(t))
	r.EXPECT().Run(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, c sh.Cmd) (sh.Result, error) {
		switch c.String() {
		case "brew leaves --installed-on-request":
			return sh.Result{}, nil
		case "brew list --cask -1":
			return sh.Result{Output: "agr\nsteam\n"}, nil
		case "brew --caskroom":
			return sh.Result{Output: room + "\n"}, nil
		case "brew info --json=v2 --cask k0nsta/apps/agr steam":
			// Homebrew 7 refuses a cask of an untrusted tap, which fails the whole call
			return sh.Result{Code: 1, Output: "Error: Refusing to load cask k0nsta/apps/agr from untrusted tap k0nsta/apps."}, nil
		}
		t.Fatalf("unexpected %s", c)
		return sh.Result{}, nil
	}).Times(4)

	strays, err := Strays(context.Background(), r, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []Stray{
		{Kind: "cask", Name: "k0nsta/apps/agr"}, // the tap comes from the receipt, not brew info
		{Kind: "cask", Name: "steam"},           // no receipt: the token as listed
	}, strays, "a failing brew info only loses the descriptions")
}

func TestAddToBrewfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.Brewfile")
	testutil.WriteFile(t, path, "brew \"git\"")
	require.NoError(t, AddToBrewfile(path, Stray{Kind: "cask", Name: "steam"}))
	require.NoError(t, AddToBrewfile(path, Stray{Kind: "brew", Name: "httpie", Desc: "User-friendly cURL replacement"}))
	assert.Equal(t, "brew \"git\"\ncask \"steam\"\n# User-friendly cURL replacement\nbrew \"httpie\"\n", testutil.ReadFile(t, path))
	assert.Equal(t, "User-friendly cURL replacement", action.ParseBrewfile([]byte(testutil.ReadFile(t, path)))[2].Comment, "the TUI shows it")
}

// recorder runs commands for real and keeps them for assertions.
type recorder struct {
	Runner
	cmds []sh.Cmd
}

func (r *recorder) Run(ctx context.Context, c sh.Cmd) (sh.Result, error) {
	r.cmds = append(r.cmds, c)
	return r.Runner.Run(ctx, c)
}

// noSSHCommand clears an inherited GIT_SSH_COMMAND for the test (sandboxes set one).
func noSSHCommand(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_SSH_COMMAND", "")
	require.NoError(t, os.Unsetenv("GIT_SSH_COMMAND"))
}

func TestPullRunsSSHInBatchMode(t *testing.T) {
	noSSHCommand(t)
	a, _ := machines(t)
	rec := &recorder{Runner: a.Runner}
	a.Runner = rec
	require.NoError(t, a.Pull(context.Background()))
	pull := rec.cmds[len(rec.cmds)-1]
	assert.Contains(t, pull.Args, "pull")
	assert.Equal(t, []string{"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=15"}, pull.Env)
}

func TestPullWithoutAnswerTimesOut(t *testing.T) {
	noSSHCommand(t)
	a, _ := machines(t)
	// a remote whose ssh never answers; the configured sshCommand is kept, so it is what runs
	git(t, a.Repo, "remote", "set-url", "origin", "ssh://git@example.invalid/x.git")
	git(t, a.Repo, "config", "core.sshCommand", "sleep 30 #")
	a.NetTimeout = 300 * time.Millisecond

	start := time.Now()
	err := a.Pull(context.Background())
	require.ErrorIs(t, err, ErrNoAnswer)
	assert.Contains(t, err.Error(), "approve the SSH key")
	assert.Less(t, time.Since(start), 10*time.Second, "the ssh grandchild is killed too")
}
