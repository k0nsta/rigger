package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/app"
	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/manifest"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/state"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
	"github.com/k0nsta/rigger/internal/testutil"
)

func TestAskStray(t *testing.T) {
	tests := map[string]struct {
		input            string
		answer           string
		all, ok, reasked bool
	}{
		"brewfile":       {input: "2\n", answer: "2", ok: true},
		"ignore":         {input: " i \n", answer: "i", ok: true},
		"later":          {input: "\n", answer: "", ok: true},
		"rest too":       {input: "3*\n", answer: "3", all: true, ok: true},
		"later for rest": {input: "*\n", answer: "", all: true, ok: true},
		"out of range":   {input: "9\n2\n", answer: "2", ok: true, reasked: true},
		"garbage":        {input: "dev\ni\n", answer: "i", ok: true, reasked: true},
		"input closed":   {input: "", ok: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			c, out := newCLI(t, true)
			answer, all, ok := c.askStray(bufio.NewReader(strings.NewReader(tt.input)), "agg [1-7/i/enter]: ", 7)
			assert.Equal(t, tt.answer, answer)
			assert.Equal(t, tt.all, all)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.reasked, strings.Contains(out.String(), "type a number from 1 to 7"))
		})
	}
}

func TestSyncPromptDecideKeysDefaultsToKeepAndCanShare(t *testing.T) {
	c, out := newCLI(t, true)
	a := &syncPrompt{c: c, in: bufio.NewReader(strings.NewReader("\ns\n"))}
	decisions := a.DecideKeys([]syncflow.KeyQuestion{{Path: "claude/settings.json", Key: "model", Value: `"opus"`, RepoValue: `"fable"`, Reason: "another machine owns this key"}, {Path: "settings.json", Key: "effortLevel", Value: `"high"`, RepoValue: `"low"`, Reason: "known per-machine setting"}})
	require.Equal(t, []syncflow.KeyDecision{{Path: "claude/settings.json", Key: "model", Keep: true}, {Path: "settings.json", Key: "effortLevel", Keep: false}}, decisions)
	assert.Contains(t, out.String(), `claude/settings.json: model is "opus" here, "fable" in the repo (another machine owns this key)`)
	assert.Contains(t, out.String(), "keep it for this machine, or share it? [K/s]")
}

func TestSyncPromptDecideKeysAcceptsKeepAndKeepsOnClosedInput(t *testing.T) {
	for _, tt := range []struct {
		name, input string
	}{
		{name: "short answer", input: "k\n"},
		{name: "full answer", input: "keep\n"},
		{name: "closed input"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newCLI(t, true)
			a := &syncPrompt{c: c, in: bufio.NewReader(strings.NewReader(tt.input))}
			decisions := a.DecideKeys([]syncflow.KeyQuestion{{Path: "settings.json", Key: "model"}})
			require.Equal(t, []syncflow.KeyDecision{{Path: "settings.json", Key: "model", Keep: true}}, decisions)
		})
	}
}

func TestSyncKeyQuestionsFlagsMachineValuesAndLeavesSharedKeysForFiles(t *testing.T) {
	repoDir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}} {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	path := filepath.Join(repoDir, "claude", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	testutil.WriteFile(t, path, `{"model":"fable","custom":"same","path":"/tmp"}`)
	testutil.WriteFile(t, filepath.Join(repoDir, "hosts", "other.yaml"), "overrides:\n  claude/settings.json:\n    custom: owned\n")
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "base"}} {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	testutil.WriteFile(t, path, `{"model":"opus","custom":"different","path":"/home/me/work","ordinary":"share"}`)
	session := &app.Session{Repo: repoDir, Home: "/home/me", Host: "laptop", HostFile: &state.HostFile{Overrides: map[string]map[string]any{}}, Local: &state.Local{SharedKeys: map[string][]string{}}, LocalPath: filepath.Join(t.TempDir(), "state.yaml"), Exec: sh.NewExec("/home/me")}
	dep := &syncDependencies{session: session, syncer: &syncer.Syncer{Repo: repoDir, Runner: session.Exec}}
	questions, err := dep.KeyQuestions(context.Background(), []syncer.Change{{Path: "claude/settings.json", Code: " M"}})
	require.NoError(t, err)
	require.Len(t, questions, 3)
	assert.Equal(t, "custom", questions[0].Key)
	assert.Equal(t, "another machine owns this key", questions[0].Reason)
	assert.Equal(t, "model", questions[1].Key)
	assert.Equal(t, "known per-machine setting", questions[1].Reason)
	assert.Equal(t, "path", questions[2].Key)
	assert.Equal(t, "contains this machine's home path", questions[2].Reason)
	// A shared choice persists locally and suppresses only that key next time.
	require.NoError(t, dep.ShareKey(context.Background(), questions[1]))
	questions, err = dep.KeyQuestions(context.Background(), []syncer.Change{{Path: "claude/settings.json", Code: " M"}})
	require.NoError(t, err)
	assert.Len(t, questions, 2)
	require.NoError(t, dep.KeepKey(context.Background(), questions[0]))
	show, err := exec.Command("git", "-C", repoDir, "show", "HEAD:hosts/laptop.yaml").CombinedOutput()
	require.NoError(t, err)
	assert.Contains(t, string(show), "custom: different")
	attrs, err := os.ReadFile(filepath.Join(repoDir, ".git", "info", "attributes"))
	require.NoError(t, err)
	assert.Contains(t, string(attrs), "claude/settings.json filter=rigger")
	changes, err := dep.syncer.Changes(context.Background())
	require.NoError(t, err)
	for _, change := range changes {
		assert.NotEqual(t, "hosts/laptop.yaml", change.Path)
	}
}

func TestCaptureLiveOverrideCommitsHostAndRestatKeepsLiveValue(t *testing.T) {
	repoDir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}} {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	source := filepath.Join(repoDir, "settings.json")
	testutil.WriteFile(t, source, `{"model":"opus"}`)
	hostPath := filepath.Join(repoDir, "hosts", "laptop.yaml")
	testutil.WriteFile(t, hostPath, "overrides:\n  settings.json:\n    model: opus\n")
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "base"}} {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	home := t.TempDir()
	target := filepath.Join(home, "settings.json")
	require.NoError(t, os.Symlink(source, target))
	testutil.WriteFile(t, target, `{"model":"fable"}`)
	localPath := filepath.Join(t.TempDir(), "state.yaml")
	session := &app.Session{Repo: repoDir, Home: home, Host: "laptop", HostFile: &state.HostFile{Overrides: map[string]map[string]any{"settings.json": {"model": "opus"}}}, Local: &state.Local{}, LocalPath: localPath, Exec: sh.NewExec(home), Manifest: &manifest.Manifest{Components: []manifest.Component{{Links: []manifest.Link{{Src: "settings.json", Dst: "~/settings.json"}}}}}}
	session.Engine = &engine.Engine{Env: &action.Env{Repo: repoDir, Home: home}}
	dep := &syncDependencies{session: session, syncer: &syncer.Syncer{Repo: repoDir, Runner: session.Exec, Overrides: session.HostFile.Overrides}}
	require.NoError(t, dep.captureLiveOverrides(context.Background()))
	assert.Equal(t, "fable", session.HostFile.Overrides["settings.json"]["model"])
	_, err := exec.Command("git", "-C", repoDir, "diff", "--quiet", "HEAD", "--", "hosts/laptop.yaml").CombinedOutput()
	require.NoError(t, err)
	require.NoError(t, dep.restatOwned(context.Background()))
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Contains(t, string(got), `"model":"fable"`)
}

func TestHandleStraysShowsProfilesAndWritesAnswers(t *testing.T) {
	repo := copyExample(t)
	mf := filepath.Join(repo, "manifest.yaml")
	data := testutil.ReadFile(t, mf)
	data = strings.Replace(data, "profiles:\n", "profiles:\n  work:\n    components: [\"@laptop\", apps]\n", 1)
	data = strings.Replace(data, "manual:", "  - {id: apps, title: Apps, group: packages, platforms: [darwin], requires: [homebrew], brewfile: brew/apps.Brewfile}\n\nmanual:", 1)
	testutil.WriteFile(t, mf, data)
	testutil.WriteFile(t, filepath.Join(repo, "brew", "apps.Brewfile"), "cask \"slack\"\n")
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "test-box.yaml"), "profile: laptop\n")

	c, out := newCLI(t, true)
	bin := t.TempDir()
	testutil.WriteFile(t, filepath.Join(bin, "brew"), `#!/bin/sh
case "$*" in
"leaves --installed-on-request") printf 'git\nagg\nvhs\nlocal-tool\n' ;;
"list --cask -1") printf 'slack\nzoom\n' ;;
"info --json=v2 --formula agg local-tool vhs") echo '{"formulae":[{"name":"agg","full_name":"agg","desc":"Asciinema gif generator"},{"name":"vhs","full_name":"vhs","desc":"Your CLI home video recorder"}]}' ;;
"info --json=v2 --cask zoom") echo '{"casks":[{"token":"zoom","full_token":"zoom","desc":"Video communication"}]}' ;;
*) echo "unexpected brew $*" >&2; exit 1 ;;
esac
`)
	require.NoError(t, os.Chmod(filepath.Join(bin, "brew"), 0o755))

	// the fake brew must win over a real one in /opt/homebrew/bin
	s, err := app.Open(app.Options{Repo: repo, Host: "test-box", Home: c.home, ExtraEnv: []string{"PATH=" + bin + ":/usr/bin:/bin"}})
	require.NoError(t, err)
	sel, err := s.Select("", nil)
	require.NoError(t, err)
	s.Platform = manifest.Darwin
	// sorted: agg → core, local-tool → ignore, vhs → a typo, then apps, zoom → later
	in := bufio.NewReader(strings.NewReader("1\ni\nx\n2\n\n"))
	require.NoError(t, c.handleStrays(context.Background(), s, sel, in, false))

	got := out.String()
	assert.Contains(t, got, "  brew agg         Asciinema gif generator\n")
	assert.Contains(t, got, "  brew local-tool\n", "no description, no trailing spaces")
	assert.Regexp(t, `(?m)^  1\s+core\s+Core CLI\s+→ laptop, server, work$`, got)
	assert.Regexp(t, `(?m)^  2\s+apps\s+Apps\s+→ work \(not on test-box\)$`, got)
	assert.Contains(t, got, "keep it on test-box only (ignore_packages in hosts/test-box.yaml)")
	assert.Contains(t, got, "type a number from 1 to 2")

	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "brew", "core.Brewfile")), "# Asciinema gif generator\nbrew \"agg\"\n")
	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "brew", "apps.Brewfile")), "# Your CLI home video recorder\nbrew \"vhs\"\n")
	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "hosts", "test-box.yaml")), "- local-tool")
	assert.NotContains(t, testutil.ReadFile(t, filepath.Join(repo, "brew", "apps.Brewfile")), "zoom", "enter leaves it for later")
}

func TestParseApplyAnswer(t *testing.T) {
	tests := map[string]struct {
		apply, drop []int
		ok          bool
	}{
		"":        {apply: []int{0, 1, 2}, ok: true},
		"all":     {apply: []int{0, 1, 2}, ok: true},
		"none":    {ok: true},
		"1 3":     {apply: []int{0, 2}, ok: true},
		"-2":      {apply: []int{0, 2}, drop: []int{1}, ok: true},
		"3 -2":    {apply: []int{2}, drop: []int{1}, ok: true},
		"none -2": {drop: []int{1}, ok: true},
		"4":       {},
		"-0":      {},
		"2 -2":    {},
		"vim":     {},
	}
	for answer, tt := range tests {
		t.Run(answer, func(t *testing.T) {
			apply, drop, ok := parseApplyAnswer(answer+"\n", 3)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.apply, apply)
			assert.Equal(t, tt.drop, drop)
		})
	}
}

// gitT runs git in dir and fails the test on error.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return string(out)
}

// syncRepo publishes a links-only setup repo (laptop: zsh, git; host box) as a bare remote and
// returns a clone of it and the remote.
func syncRepo(t *testing.T) (repo, remote string) {
	t.Helper()
	// links only, so the pending list is the same on every machine
	seed := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
profiles:
  laptop: {components: [zsh, git]}
components:
  - {id: zsh, group: shell, links: [{src: zsh/.zshrc, dst: ~/.zshrc}]}
  - {id: git, group: shell, links: [{src: git/.gitconfig, dst: ~/.gitconfig}]}
`,
		"zsh/.zshrc":     "# zsh\npath=~/Library/Tool\n",
		"git/.gitconfig": "# git\n",
		"hosts/box.yaml": "profile: laptop\n",
	})
	gitT(t, seed, "init", "-q", "-b", "main")
	gitT(t, seed, "add", ".")
	gitT(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	remote = filepath.Join(t.TempDir(), "setup.git")
	gitT(t, "", "clone", "-q", "--bare", seed, remote)
	repo = filepath.Join(t.TempDir(), "setup")
	gitT(t, "", "clone", "-q", remote, repo)
	gitT(t, repo, "config", "user.name", "box")
	gitT(t, repo, "config", "user.email", "box@example.com")
	return repo, remote
}

func addSyncComponent(t *testing.T, repo, component string) {
	t.Helper()
	path := filepath.Join(repo, "manifest.yaml")
	data := testutil.ReadFile(t, path)
	data = strings.Replace(data, "components: [zsh, git]", "components: [zsh, git, "+component+"]", 1)
	data += "  - {id: " + component + ", group: shell, cmds: [{check: \"false\", run: \"false\"}]}\n"
	testutil.WriteFile(t, path, data)
	gitT(t, repo, "add", "manifest.yaml")
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-q", "-m", "add "+component)
}

func TestSyncNotFinished(t *testing.T) {
	for _, noPush := range []bool{false, true} {
		name := "push"
		if noPush {
			name = "no-push"
		}
		t.Run(name, func(t *testing.T) {
			repo, remote := syncRepo(t)
			addSyncComponent(t, repo, "broken")
			c, out := newCLI(t, true)
			args := []string{"sync", "--yes", "--repo", repo, "--host", "box"}
			if noPush {
				args = append(args, "--no-push")
			}
			err := c.run(context.Background(), args)
			require.ErrorContains(t, err, "not finished: failed [broken], skipped []")
			assert.NotContains(t, out.String(), "in sync")
			if noPush {
				assert.Contains(t, out.String(), "not pushed (--no-push)")
				assert.NotContains(t, gitT(t, remote, "show", "main:manifest.yaml"), "id: broken")
			} else {
				assert.Contains(t, gitT(t, remote, "show", "main:manifest.yaml"), "id: broken", "the push happens before reporting apply failures")
			}
		})
	}
}

func TestSyncListsWaitingSecrets(t *testing.T) {
	repo, _ := syncRepo(t)
	path := filepath.Join(repo, "manifest.yaml")
	data := testutil.ReadFile(t, path)
	data = strings.Replace(data, "components: [zsh, git]", "components: [zsh, git, private, dependent]", 1)
	data += "  - {id: private, group: shell, cmds: [{check: \"false\", run: \"true\", secrets: [TOKEN]}]}\n"
	data += "  - {id: dependent, group: shell, requires: [private], cmds: [{check: \"false\", run: \"true\"}]}\n"
	testutil.WriteFile(t, path, data)
	gitT(t, repo, "add", "manifest.yaml")
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-q", "-m", "add private")
	c, out := newCLI(t, true)
	err := c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--repo", repo, "--host", "box"})
	require.ErrorContains(t, err, "not finished: failed [], skipped [private, dependent]")
	assert.Contains(t, out.String(), "waiting for a secret: private")
	assert.Contains(t, out.String(), "missing secrets (components needing them are skipped): TOKEN")
	assert.Contains(t, out.String(), "--  private skipped: waiting for a secret:")
	assert.Contains(t, out.String(), "--  dependent skipped: needs private")
	assert.NotContains(t, out.String(), "in sync")
}

func TestSyncOnlyWaitingSecretIsSkipped(t *testing.T) {
	repo, _ := syncRepo(t)
	path := filepath.Join(repo, "manifest.yaml")
	data := testutil.ReadFile(t, path)
	data = strings.Replace(data, "components: [zsh, git]", "components: [private]", 1)
	data += "  - {id: private, group: shell, cmds: [{check: \"false\", run: \"true\", secrets: [TOKEN]}]}\n"
	testutil.WriteFile(t, path, data)
	gitT(t, repo, "add", "manifest.yaml")
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-q", "-m", "add private")
	c, out := newCLI(t, true)
	err := c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--repo", repo, "--host", "box"})
	require.ErrorContains(t, err, "not finished: failed [], skipped [private]")
	assert.Contains(t, out.String(), "waiting for a secret: private")
	assert.Contains(t, out.String(), "private skipped: waiting for a secret:")
}

func TestSyncAsksAboutClashBeforePull(t *testing.T) {
	repo, remote := syncRepo(t)
	testutil.WriteFile(t, filepath.Join(repo, "git", ".gitconfig"), "# local edit\n")
	remoteWork := filepath.Join(t.TempDir(), "remote-work")
	gitT(t, "", "clone", "-q", remote, remoteWork)
	testutil.WriteFile(t, filepath.Join(remoteWork, "git", ".gitconfig"), "# remote edit\n")
	gitT(t, remoteWork, "add", "git/.gitconfig")
	gitT(t, remoteWork, "-c", "user.name=other", "-c", "user.email=other@example.com", "commit", "-q", "-m", "remote edit")
	gitT(t, remoteWork, "push", "-q", "origin", "main")

	c, out := newCLI(t, true)
	c.in = strings.NewReader("none\ny\n")
	err := c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box", "--no-push"})
	require.NoError(t, err)
	got := out.String()
	assert.Less(t, strings.Index(got, "drop your edits to them"), strings.Index(got, "pulling…"))
	assert.Equal(t, "# remote edit\n", testutil.ReadFile(t, filepath.Join(repo, "git", ".gitconfig")))
}

func TestSyncCleanRunSaysInSync(t *testing.T) {
	repo, _ := syncRepo(t)
	c, out := newCLI(t, true)
	require.NoError(t, c.run(context.Background(), []string{"sync", "--yes", "--repo", repo, "--host", "box"}))
	assert.Contains(t, out.String(), "in sync")
}

func TestSyncRegistersOverrideFilter(t *testing.T) {
	repo, _ := syncRepo(t)
	manifestPath := filepath.Join(repo, "manifest.yaml")
	testutil.WriteFile(t, manifestPath, testutil.ReadFile(t, manifestPath)+"  - {id: settings, group: shell, links: [{src: settings.json, dst: ~/.settings.json}]}\n")
	testutil.WriteFile(t, filepath.Join(repo, "settings.json"), "{\"model\":\"shared\"}\n")
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "box.yaml"), "profile: laptop\noverrides:\n  settings.json:\n    model: opus\n")
	gitT(t, repo, "add", "manifest.yaml", "settings.json", "hosts/box.yaml")
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-q", "-m", "add override")
	c, _ := newCLI(t, true)
	require.NoError(t, c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--repo", repo, "--host", "box"}))
	assert.Contains(t, gitT(t, repo, "config", "--get", "filter.rigger.clean"), "filter clean --host 'box' %f")
	attrs, err := os.ReadFile(filepath.Join(repo, ".git", "info", "attributes"))
	require.NoError(t, err)
	assert.Contains(t, string(attrs), "settings.json filter=rigger")
}

func TestSyncAppliesPickedAndDropsFromHost(t *testing.T) {
	repo, remote := syncRepo(t)
	c, out := newCLI(t, true)
	// the laptop profile brings [1] zsh and [2] git here
	c.in = strings.NewReader("2 -1\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box"}))

	got := out.String()
	assert.Contains(t, got, "  [1] zsh (missing)\n")
	assert.Contains(t, got, "      link ~/.zshrc → zsh/.zshrc\n")
	assert.Contains(t, got, "      in profile laptop, which this machine uses\n")
	assert.NotContains(t, got, "~/.zshrc missing", "the summary column is replaced by readable steps")
	assert.Contains(t, got, "dropped zsh from hosts/box.yaml")
	assert.Equal(t, filepath.Join(repo, "git", ".gitconfig"), testutil.Readlink(t, filepath.Join(c.home, ".gitconfig")))
	assert.NoFileExists(t, filepath.Join(c.home, ".zshrc"))
	assert.Equal(t, "profile: laptop\nremove:\n    - zsh\n", gitT(t, remote, "show", "main:hosts/box.yaml"), "the drop is committed and pushed")
}

func TestSyncFromAnotherCheckoutNotesRememberedRepoOnce(t *testing.T) {
	repo, _ := syncRepo(t)
	worktree := filepath.Join(t.TempDir(), "worktree")
	gitT(t, repo, "worktree", "add", "-q", "-b", "feature", worktree)
	c, out := newCLI(t, true)
	l := &state.Local{Repo: repo, Host: "box"}
	require.NoError(t, l.Save(state.LocalPath(c.home)))
	t.Chdir(worktree)
	require.NoError(t, c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--host", "box"}))
	note := "using the setup repo at " + repo + " (this is another checkout; pass --repo to use it)"
	assert.Equal(t, 1, strings.Count(out.String(), note))
}

func TestSyncCommitsOneChangeAndKeepsTheOther(t *testing.T) {
	repo, remote := syncRepo(t)
	testutil.WriteFile(t, filepath.Join(repo, "git", ".gitconfig"), "# git, edited\n")
	testutil.WriteFile(t, filepath.Join(repo, "zsh", ".zshrc"), "# zsh, edited\n")
	c, out := newCLI(t, true)
	// commit [1] git/.gitconfig only, apply nothing
	c.in = strings.NewReader("1\nnone\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box"}))

	assert.Contains(t, out.String(), "  [1] changed  git/.gitconfig\n  [2] changed  zsh/.zshrc\n", "states in words, not git's codes")
	assert.Contains(t, out.String(), "committed 1 file(s)")
	assert.Equal(t, "# git, edited\n", gitT(t, remote, "show", "main:git/.gitconfig"), "the picked change is pushed")
	assert.Equal(t, "# zsh, edited\n", testutil.ReadFile(t, filepath.Join(repo, "zsh", ".zshrc")), "the other edit stays")
	assert.Contains(t, gitT(t, repo, "status", "--porcelain"), " M zsh/.zshrc", "and stays uncommitted")
}

func TestSyncWarnsAboutHomePath(t *testing.T) {
	repo, _ := syncRepo(t)
	c, out := newCLI(t, true)
	testutil.WriteFile(t, filepath.Join(repo, "zsh", ".zshrc"), "# zsh\npath="+filepath.Join(c.home, "Library/Tool")+"\n")
	c.in = strings.NewReader("none\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box", "--no-push"}))

	got := out.String()
	warning := "warning: zsh/.zshrc: replaces ~/Library/Tool with this machine's home path"
	assert.Contains(t, got, warning)
	assert.Less(t, strings.Index(got, warning), strings.Index(got, "commit which?"), "warning appears before the commit question")
	assert.NotContains(t, got, "committed 1 file(s)")
}

func TestSyncYesWarnsAndCommitsHomePath(t *testing.T) {
	repo, _ := syncRepo(t)
	c, out := newCLI(t, true)
	testutil.WriteFile(t, filepath.Join(repo, "zsh", ".zshrc"), "# zsh\npath="+filepath.Join(c.home, "Library/Tool")+"\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--repo", repo, "--host", "box"}))

	assert.Contains(t, out.String(), "warning: zsh/.zshrc: replaces ~/Library/Tool with this machine's home path")
	assert.Contains(t, out.String(), "committed 1 file(s)")
	assert.Equal(t, "# zsh\npath="+filepath.Join(c.home, "Library/Tool")+"\n", gitT(t, repo, "show", "HEAD:zsh/.zshrc"))
}

func TestSyncSaysSeedKept(t *testing.T) {
	seed := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
profiles:
  laptop: {components: [config]}
components:
  - {id: config, group: shell, seeds: [{src: config.toml, dst: ~/.config/tool/config.toml}]}
`,
		"config.toml":    "theme = \"repo\"\n",
		"hosts/box.yaml": "profile: laptop\n",
	})
	gitT(t, seed, "init", "-q", "-b", "main")
	gitT(t, seed, "add", ".")
	gitT(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	remote := filepath.Join(t.TempDir(), "setup.git")
	gitT(t, "", "clone", "-q", "--bare", seed, remote)
	repo := filepath.Join(t.TempDir(), "setup")
	gitT(t, "", "clone", "-q", remote, repo)
	gitT(t, repo, "config", "user.name", "box")
	gitT(t, repo, "config", "user.email", "box@example.com")
	c, out := newCLI(t, true)
	testutil.WriteFile(t, filepath.Join(c.home, ".config", "tool", "config.toml"), "theme = \"local\"\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--repo", repo, "--host", "box"}))
	assert.Contains(t, out.String(), "both the template and live file changed; kept the live file")
	assert.Equal(t, "theme = \"local\"\n", testutil.ReadFile(t, filepath.Join(c.home, ".config", "tool", "config.toml")))
}

func TestSyncStopsWhenALeftOutFileChangedOnTheRemote(t *testing.T) {
	repo, remote := syncRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", remote, other)
	testutil.WriteFile(t, filepath.Join(other, "zsh", ".zshrc"), "# zsh, from another machine\n")
	gitT(t, other, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-qam", "other")
	gitT(t, other, "push", "-q", "origin", "main")

	testutil.WriteFile(t, filepath.Join(repo, "zsh", ".zshrc"), "# zsh, edited\n")

	t.Run("keep the edit", func(t *testing.T) {
		c, out := newCLI(t, true)
		// commit none, then keep the edit
		c.in = strings.NewReader("none\n\n")
		err := c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box"})
		assert.Contains(t, out.String(), "1 file(s) you left out of the commit changed on the remote too (zsh/.zshrc)")
		require.ErrorContains(t, err, "sync stopped, your edits are kept")
		assert.Contains(t, err.Error(), "run rigger sync again and either pick them to commit your edit, or drop your edit when it asks")
		assert.NotContains(t, err.Error(), "stash")
		assert.Equal(t, "# zsh, edited\n", testutil.ReadFile(t, filepath.Join(repo, "zsh", ".zshrc")))
	})
	t.Run("drop the edit", func(t *testing.T) {
		c, out := newCLI(t, true)
		// commit none, drop the edit, apply nothing
		c.in = strings.NewReader("none\ny\nnone\n")
		require.NoError(t, c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box"}))
		assert.Contains(t, out.String(), "dropped your edits to 1 file(s)")
		assert.Equal(t, "# zsh, from another machine\n", testutil.ReadFile(t, filepath.Join(repo, "zsh", ".zshrc")), "pulled the remote's version")
		assert.Empty(t, gitT(t, repo, "status", "--porcelain"))
	})
}

// layoutsRepo publishes a setup repo with a layouts component (laptop: zsh, layouts) and
// this host's snapshot, and returns a clone of it and the remote.
func layoutsRepo(t *testing.T, snapshotHost string) (repo, remote string) {
	t.Helper()
	seed := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
profiles:
  laptop: {components: [zsh, layouts]}
components:
  - {id: zsh, group: shell, links: [{src: zsh/.zshrc, dst: ~/.zshrc}]}
  - {id: layouts, title: app layouts, group: shell, layouts: {src: app/layouts, dst: ~/app, files: ["*.json"]}}
`,
		"zsh/.zshrc": "# zsh\n",
		"app/layouts/" + snapshotHost + "/window.json": "{\"w\": 1}\n",
		"hosts/box.yaml": "profile: laptop\n",
	})
	gitT(t, seed, "init", "-q", "-b", "main")
	gitT(t, seed, "add", ".")
	gitT(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	remote = filepath.Join(t.TempDir(), "setup.git")
	gitT(t, "", "clone", "-q", "--bare", seed, remote)
	repo = filepath.Join(t.TempDir(), "setup")
	gitT(t, "", "clone", "-q", remote, repo)
	gitT(t, repo, "config", "user.name", "box")
	gitT(t, repo, "config", "user.email", "box@example.com")
	return repo, remote
}

// Another machine removed the layouts component and its snapshots; this one still exported
// its snapshot on every sync, so its pull always clashed with that delete.
func TestSyncDropsLayoutsTheRemoteRemoved(t *testing.T) {
	for _, snapshotHost := range []string{"box", "other"} {
		t.Run("snapshot of "+snapshotHost, func(t *testing.T) { syncDropsLayoutsTheRemoteRemoved(t, snapshotHost) })
	}
}

// syncDropsLayoutsTheRemoteRemoved runs the case with the repo's snapshot made on snapshotHost:
// on "other", box's exports were never committed, so every leftover file is new.
func syncDropsLayoutsTheRemoteRemoved(t *testing.T, snapshotHost string) {
	t.Helper()
	repo, remote := layoutsRepo(t, snapshotHost)
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", remote, other)
	m := testutil.ReadFile(t, filepath.Join(other, "manifest.yaml"))
	m = strings.Replace(m, "[zsh, layouts]", "[zsh]", 1)
	m = m[:strings.Index(m, "  - {id: layouts")]
	testutil.WriteFile(t, filepath.Join(other, "manifest.yaml"), m)
	gitT(t, other, "rm", "-q", "-r", "app")
	gitT(t, other, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-qam", "drop layouts")
	gitT(t, other, "push", "-q", "origin", "main")

	c, out := newCLI(t, true)
	testutil.WriteFile(t, filepath.Join(c.home, "app", "window.json"), "{\"w\": 2}\n")
	// what earlier syncs exported: a changed snapshot and a new one
	testutil.WriteFile(t, filepath.Join(repo, "app", "layouts", "box", "window.json"), "{\"w\": 2}\n")
	testutil.WriteFile(t, filepath.Join(repo, "app", "layouts", "box", "other.json"), "{}\n")
	// drop the snapshot (enter = yes), apply nothing
	c.in = strings.NewReader("\nnone\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--repo", repo, "--host", "box"}))

	got := out.String()
	assert.Contains(t, got, "app layouts: removed from the repo on the remote, so not exported here any more")
	assert.Contains(t, got, "dropped 2 file(s) in app/layouts/box")
	assert.NotContains(t, got, "layout file(s) of layouts")
	assert.NoDirExists(t, filepath.Join(repo, "app"), "the pull removed the snapshots")
	assert.Empty(t, gitT(t, repo, "status", "--porcelain"))
	assert.Equal(t, "{\"w\": 2}\n", testutil.ReadFile(t, filepath.Join(c.home, "app", "window.json")), "the app's own file stays")
}

// A layouts component added here and not pushed yet is not one the remote removed.
func TestSyncExportsLayoutsAddedOnlyHere(t *testing.T) {
	repo, _ := syncRepo(t)
	path := filepath.Join(repo, "manifest.yaml")
	m := strings.Replace(testutil.ReadFile(t, path), "components: [zsh, git]", "components: [zsh, git, layouts]", 1)
	m += "  - {id: layouts, group: shell, layouts: {src: app/layouts, dst: ~/app, files: [\"*.json\"]}}\n"
	testutil.WriteFile(t, path, m)
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-qam", "add layouts")
	c, out := newCLI(t, true)
	testutil.WriteFile(t, filepath.Join(c.home, "app", "window.json"), "{}\n")
	require.NoError(t, c.run(context.Background(), []string{"sync", "--yes", "--no-push", "--repo", repo, "--host", "box"}))
	assert.Contains(t, out.String(), "exported 1 layout file(s) of layouts")
	assert.NotContains(t, out.String(), "removed from the repo on the remote")
	assert.Equal(t, "{}\n", gitT(t, repo, "show", "HEAD:app/layouts/box/window.json"), "the export is committed")
}

// Without an answer from the remote, sync exports as it always did and the pull reports the error.
func TestSyncExportsLayoutsWhenTheRemoteDoesNotAnswer(t *testing.T) {
	repo, _ := layoutsRepo(t, "box")
	gitT(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	c, out := newCLI(t, true)
	testutil.WriteFile(t, filepath.Join(c.home, "app", "window.json"), "{\"w\": 2}\n")
	err := c.run(context.Background(), []string{"sync", "--yes", "--repo", repo, "--host", "box"})
	require.Error(t, err)
	assert.Contains(t, out.String(), "exported 1 layout file(s) of layouts")
	assert.Contains(t, out.String(), "committed 1 file(s)", "the local commit still happens")
}

func TestConflictFix(t *testing.T) {
	fix := conflictFix("~/setup")
	assert.Contains(t, fix, "git -C ~/setup pull --rebase")
	assert.Contains(t, fix, "git -C ~/setup rebase --continue")
	assert.True(t, strings.HasSuffix(fix, "rigger sync"))
}

func TestDecideReplacedLinks(t *testing.T) {
	replaced := []engine.ComponentStatus{{Component: &manifest.Component{ID: "zsh"}, Actions: []engine.ActionStatus{
		// This target comes from a manifest dst of ${CODE}/.zshrc.
		{Kind: engine.KindLink, Target: "~/code/.zshrc", Status: action.Differs},
		{Kind: engine.KindLink, Target: "~/.gitconfig", Status: action.Missing},
	}}}
	key := "link:~/code/.zshrc"
	tests := map[string]struct {
		yes          bool
		input        string
		adopt, leave bool
	}{
		"yes leaves it":         {yes: true, leave: true},
		"a adopts":              {input: "a\n", adopt: true},
		"k keeps the repo file": {input: "x\nk\n"},
		"enter leaves it":       {input: "\n", leave: true},
		"closed input leaves":   {input: "", leave: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			c := &cli{out: &out}
			d := c.decideReplacedLinks(bufio.NewReader(strings.NewReader(tt.input)), replaced, tt.yes, "/home/u")
			assert.Equal(t, tt.adopt, d.Adopt[key])
			assert.Equal(t, tt.leave, d.Leave[key])
			assert.False(t, d.Leave["link:~/.gitconfig"], "a missing link is created as usual")
			if tt.yes {
				assert.Contains(t, out.String(), "warning: ~/code/.zshrc is a real file now")
				assert.Contains(t, out.String(), "rigger adopt ~/code/.zshrc")
			}
		})
	}
}
