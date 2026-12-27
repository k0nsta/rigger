package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/k0nsta/rigger/internal/app"
	"github.com/k0nsta/rigger/internal/jsonout"
	"github.com/k0nsta/rigger/internal/repo"
	"github.com/k0nsta/rigger/internal/skill"
	"github.com/k0nsta/rigger/internal/state"
	"github.com/k0nsta/rigger/internal/testutil"
)

// copyExample copies the example setup repo into a temp dir so tests can write hosts/.
func copyExample(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	require.NoError(t, os.CopyFS(dst, os.DirFS("../../example")))
	return dst
}

// newCLI returns a cli writing into buffers, with a temp HOME and XDG config.
func newCLI(t *testing.T, tty bool) (*cli, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("RIGGER_REPO", "")
	var out bytes.Buffer
	return &cli{out: &out, err: &out, in: strings.NewReader(""), isTTY: tty, home: home}, &out
}

func TestVersionAndHelp(t *testing.T) {
	c, out := newCLI(t, false)
	require.NoError(t, c.run(context.Background(), []string{"version"}))
	assert.Equal(t, "rigger dev\n", out.String())
	require.ErrorContains(t, c.run(context.Background(), nil), "usage: rigger")
	require.ErrorContains(t, c.run(context.Background(), []string{"nope"}), `unknown command "nope"`)
}

func TestNoteElsewhereWritesToErrorStream(t *testing.T) {
	c, _ := newCLI(t, false)
	var errOut bytes.Buffer
	c.err = &errOut
	c.noteElsewhere(&app.Session{Home: c.home, Repo: filepath.Join(c.home, "setup"), Elsewhere: filepath.Join(c.home, "worktree")})
	assert.Equal(t, "using the setup repo at ~/setup (this is another checkout; pass --repo to use it)\n", errOut.String())
}

func TestValidate(t *testing.T) {
	c, out := newCLI(t, false)
	require.NoError(t, c.run(context.Background(), []string{"validate", "../../example"}))
	assert.Contains(t, out.String(), "ok")
	require.ErrorContains(t, c.run(context.Background(), []string{"validate", t.TempDir()}), "read manifest")
}

func TestJSONRunWritesOneRecord(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		wantState string
	}{
		{"success", []string{"validate", "../../example", "--json"}, "done"},
		{"failure", []string{"validate", t.TempDir(), "--json"}, "error"},
		{"flag error", []string{"validate", "--unknown", "--json"}, "error"},
		{"usage", []string{"--json"}, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newCLI(t, false)
			var stdout, stderr bytes.Buffer
			c.out, c.err = &stdout, &stderr
			err := c.run(context.Background(), tc.args)
			var code exitCode
			require.ErrorAs(t, err, &code)
			var record map[string]any
			dec := json.NewDecoder(strings.NewReader(stdout.String()))
			require.NoError(t, dec.Decode(&record))
			var extra any
			assert.ErrorIs(t, dec.Decode(&extra), io.EOF)
			assert.Equal(t, tc.wantState, record["state"])
			assert.Equal(t, float64(1), record["v"])
			if tc.name == "success" {
				golden, readErr := os.ReadFile("testdata/json/validate.json")
				require.NoError(t, readErr)
				var want map[string]any
				require.NoError(t, json.Unmarshal(golden, &want))
				assert.Equal(t, want, record)
			}
			wantCode := exitCode(1)
			if tc.wantState == "done" {
				wantCode = 0
			}
			assert.Equal(t, wantCode, code)
		})
	}
}

func assertJSONFixtureFields(t *testing.T, record map[string]any, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "json", name))
	require.NoError(t, err)
	var expected map[string]any
	require.NoError(t, json.Unmarshal(data, &expected))
	for key, value := range expected {
		assertJSONSubset(t, record[key], value, "fixture "+name+" field "+key)
	}
}

func assertJSONSubset(t *testing.T, got, want any, message string) {
	t.Helper()
	switch expected := want.(type) {
	case map[string]any:
		actual, ok := got.(map[string]any)
		require.True(t, ok, message)
		for key, value := range expected {
			assertJSONSubset(t, actual[key], value, message+"."+key)
		}
	case []any:
		actual, ok := got.([]any)
		require.True(t, ok, message)
		require.GreaterOrEqual(t, len(actual), len(expected), message)
		for i, value := range expected {
			assertJSONSubset(t, actual[i], value, message)
		}
	default:
		assert.Equal(t, want, got, message)
	}
}

func TestJSONRejectsYesAndExitCodes(t *testing.T) {
	c, _ := newCLI(t, false)
	var stdout bytes.Buffer
	c.out = &stdout
	c.err = io.Discard
	err := c.run(context.Background(), []string{"apply", "--yes", "--json"})
	var code exitCode
	require.ErrorAs(t, err, &code)
	assert.Equal(t, exitCode(jsonout.ExitError), code)
	assert.Contains(t, stdout.String(), `"kind":"usage"`)
	assert.Equal(t, []int{0, 1, 3, 4}, []int{jsonout.ExitCode(jsonout.Done), jsonout.ExitCode(jsonout.Error), jsonout.ExitCode(jsonout.NeedsAnswers), jsonout.ExitCode(jsonout.NeedsPerson)})

	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop: {components: [base]}
components:
  - id: base
    title: Base
    group: system
    cmds: [{run: "true", check: "false"}]
`)
	stdout.Reset()
	err = c.run(context.Background(), []string{"apply", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--only", "base", "--json"})
	assertJSONExit(t, err, 0)
	var record map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &record))
	require.NotEmpty(t, record["log"], "apply run record should name its run log")
}

func TestApplyJSONDryRunAndRun(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		t.Run(map[bool]string{true: "dry-run", false: "run"}[dryRun], func(t *testing.T) {
			c, _ := newCLI(t, false)
			repoDir := filepath.Join(c.home, "setup")
			testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop: {components: [base]}
components:
  - id: base
    title: Base
    group: system
    cmds: [{run: "true", check: "false"}]
`)
			args := []string{"apply", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--only", "base"}
			if dryRun {
				args = append(args, "--dry-run")
			}
			args = append(args, "--json")
			var stdout, stderr bytes.Buffer
			c.out, c.err = &stdout, &stderr
			assertJSONExit(t, c.run(context.Background(), args), 0)
			var got map[string]any
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &got), "%s", stderr.String())
			assert.Equal(t, "done", got["state"])
			assert.Equal(t, dryRun, got["dry_run"])
			assert.Equal(t, "laptop", got["profile"])
			if dryRun {
				assert.Equal(t, float64(1), got["pending"])
				assertJSONFixtureFields(t, got, "apply-dry-run.json")
				return
			}
			assert.Equal(t, []any{"base"}, got["applied"])
			assertJSONFixtureFields(t, got, "apply-run.json")
		})
	}
}

func TestApplyJSONReportsUnreadableOpSecretAsNeedsPerson(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop: {components: [private]}
components:
  - id: private
    group: tools
    cmds: [{run: "true", check: "false", secrets: [TOKEN]}]
`)
	testutil.WriteFile(t, filepath.Join(c.home, ".config", "rigger", "secrets.env"), "TOKEN=op://vault/item/token\n")
	bin := filepath.Join(c.home, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	testutil.WriteFile(t, filepath.Join(bin, "op"), "#!/bin/sh\nexit 1\n")
	require.NoError(t, os.Chmod(filepath.Join(bin, "op"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var stdout bytes.Buffer
	c.out = &stdout
	c.err = io.Discard
	err := c.run(context.Background(), []string{"apply", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--json"})
	assertJSONExit(t, err, jsonout.ExitNeedsPerson)
	var record map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &record))
	require.Equal(t, "needs_person", record["state"])
	person := record["person"].([]any)
	require.Len(t, person, 1)
	assert.Equal(t, "secret", person[0].(map[string]any)["needs"])
}

func TestApplyJSONLinkQuestionRound(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles: {}
components:
  - id: cfg
    group: files
    links: [{src: settings, dst: ~/.settings}]
`)
	testutil.WriteFile(t, filepath.Join(repoDir, "settings"), "repo\n")
	testutil.WriteFile(t, filepath.Join(repoDir, "hosts", "box.yaml"), "add: [cfg]\n")
	testutil.WriteFile(t, filepath.Join(c.home, ".settings"), "live\n")
	base := []string{"apply", "--repo", repoDir, "--host", "box", "--only", "cfg"}
	first := runSyncJSON(t, c, base...)
	assertJSONFixtureFields(t, first, "apply-question.json")
	questions := syncQuestions(t, first)
	require.Len(t, questions, 1)
	assert.Equal(t, "replaced_link", questions[0]["kind"])
	assert.Equal(t, "link:~/.settings", questions[0]["id"])
	answer, _ := json.Marshal(map[string]string{"link:~/.settings": "leave"})
	args := append(append([]string{}, base...), "--answers", string(answer), "--json")
	var stdout bytes.Buffer
	c.out = &stdout
	c.err = io.Discard
	err := c.run(context.Background(), args)
	assertJSONExit(t, err, 0)
	var second map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &second))
	assert.Equal(t, "done", second["state"])
	assert.Equal(t, []any{"cfg"}, second["applied"])
}

func TestApplyJSONNeedsPerson(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles: {}
components:
  - id: broken
    group: system
    cmds: [{run: "false"}]
`)
	var stdout bytes.Buffer
	c.out = &stdout
	c.err = io.Discard
	err := c.run(context.Background(), []string{"apply", "--repo", repoDir, "--host", "box", "--only", "broken", "--json"})
	assertJSONExit(t, err, 4)
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "needs_person", got["state"])
	assert.Equal(t, "failed", got["person"].([]any)[0].(map[string]any)["needs"])
	assertJSONFixtureFields(t, got, "apply-person.json")
}

func TestHeldRepoLockReportsBusy(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), "version: 1\nprofiles:\n  laptop:\n    components: []\ncomponents: []\n")
	lock, err := app.AcquireLock(context.Background(), c.home, repoDir)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()

	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	err = c.run(context.Background(), []string{"apply", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--json"})
	assertJSONExit(t, err, 1)
	var record map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &record))
	assert.Equal(t, "busy", record["error"].(map[string]any)["kind"])

	stdout.Reset()
	c.isTTY = true
	err = c.run(context.Background(), []string{"apply", "--repo", repoDir, "--host", "box", "--profile", "laptop"})
	require.ErrorIs(t, err, app.ErrBusy)
	assert.Contains(t, err.Error(), "setup repo is busy")
}

func TestStatusJSONGolden(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "hosts"), 0o755))
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop:
    components: [base]
components:
  - id: base
    title: Base tools
    group: system
    cmds:
      - run: true
        check: "true"
  - id: cfg
    group: system
    links: [{src: settings.json, dst: ~/.settings.json}]
`)
	testutil.WriteFile(t, filepath.Join(repoDir, "settings.json"), "{\"model\":\"shared\"}\n")
	testutil.WriteFile(t, filepath.Join(repoDir, "hosts", "box.yaml"), "profile: laptop\nadd: [base]\noverrides:\n  settings.json:\n    model: opus\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-qm", "init"}} {
		require.NoError(t, exec.Command("git", append([]string{"-C", repoDir}, args...)...).Run())
	}
	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	err := c.run(context.Background(), []string{"status", "--repo", repoDir, "--host", "box", "--json"})
	assertJSONExit(t, err, 0)
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	wantBytes, readErr := os.ReadFile("testdata/json/status-overrides.json")
	require.NoError(t, readErr)
	var want map[string]any
	require.NoError(t, json.Unmarshal(wantBytes, &want))
	want["platform"] = runtime.GOOS
	assert.Equal(t, want, got)
}

func TestStatusJSONMissingSecretByNameOnly(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop:
    components: [private]
components:
  - id: private
    title: Private config
    group: system
    seeds:
      - src: private.template
        dst: ~/.private-config
        secrets: [TOKEN]
`)
	testutil.WriteFile(t, filepath.Join(repoDir, "private.template"), "token=${TOKEN}\n")
	secretsPath := filepath.Join(c.home, ".config", "rigger", "secrets.env")
	testutil.WriteFile(t, secretsPath, "TOKEN=op://vault/item/token\n")
	bin := filepath.Join(c.home, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	testutil.WriteFile(t, filepath.Join(bin, "op"), "#!/bin/sh\necho signed out >&2\nexit 1\n")
	require.NoError(t, os.Chmod(filepath.Join(bin, "op"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	err := c.run(context.Background(), []string{"status", "--repo", repoDir, "--host", "box", "--json"})
	assertJSONExit(t, err, 0)
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, []any{"TOKEN"}, got["missing_secrets"])
	assert.NotContains(t, stdout.String(), "op://")
	assert.NotContains(t, stdout.String(), "signed out")
	components := got["components"].([]any)
	assert.Equal(t, "needs-secret", components[0].(map[string]any)["state"])
}

func TestStatusJSONOffDefaultBranch(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop:
    components: []
components: []
`)
	gitTest(t, repoDir, "init", "-q", "-b", "main")
	gitTest(t, repoDir, "config", "user.email", "test@example.com")
	gitTest(t, repoDir, "config", "user.name", "Test")
	gitTest(t, repoDir, "add", ".")
	gitTest(t, repoDir, "commit", "-qm", "initial")
	gitTest(t, repoDir, "branch", "feature")
	gitTest(t, repoDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	gitTest(t, repoDir, "switch", "feature")
	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	assertJSONExit(t, c.run(context.Background(), []string{"status", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--json"}), 0)
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	branch := got["branch"].(map[string]any)
	assert.Equal(t, "feature", branch["name"])
	assert.Equal(t, "main", branch["default"])
	assert.Equal(t, true, branch["off_default"])
}

func TestStatusJSONErrorKinds(t *testing.T) {
	assert.Equal(t, "no_host", jsonError(fmt.Errorf("hosts/box.yaml %w", app.ErrNoHost)).Kind)
	assert.Equal(t, "no_profile", jsonError(app.ErrNoProfile).Kind)
	assert.Equal(t, "other", jsonError(errors.New("invalid profile in manifest")).Kind)
	// An omitted profile in a repo with multiple profiles is a readable JSON error record.
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  one: {components: []}
  two: {components: []}
components: []
`)
	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	err := c.run(context.Background(), []string{"status", "--repo", repoDir, "--host", "box", "--json"})
	var code exitCode
	require.ErrorAs(t, err, &code)
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "no_profile", got["error"].(map[string]any)["kind"])
}

func gitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

func assertJSONExit(t *testing.T, err error, want int) {
	t.Helper()
	var code exitCode
	require.ErrorAs(t, err, &code)
	assert.Equal(t, exitCode(want), code)
}

func TestJSONCancelledRunStopsChildAndWritesError(t *testing.T) {
	repo := t.TempDir()
	testutil.WriteFile(t, filepath.Join(repo, "manifest.yaml"), `version: 1
profiles:
  test:
    components: [slow]
components:
  - id: slow
    title: Slow
    group: base
    cmds:
      - run: sleep 30
`)
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "box.yaml"), "profile: test\n")
	c, _ := newCLI(t, true)
	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	c.in = strings.NewReader("y\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- c.run(ctx, []string{"apply", "--repo", repo, "--host", "box", "--json"}) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		var code exitCode
		require.ErrorAs(t, err, &code)
		assert.Equal(t, exitCode(1), code)
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled command did not stop")
	}
	assert.Less(t, time.Since(started), 5*time.Second)
	var record map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &record))
	assert.Equal(t, "error", record["state"])
	assert.Equal(t, float64(1), record["v"])
}

func TestSkillInstallCLI(t *testing.T) {
	t.Run("prints tilde paths", func(t *testing.T) {
		c, out := newCLI(t, false)
		require.NoError(t, c.run(context.Background(), []string{"skill", "install"}))
		assert.Equal(t, "~/.claude/skills/rigger/SKILL.md\n~/.agents/skills/rigger/SKILL.md\n", out.String())
		for _, path := range skill.Paths(c.home) {
			assert.FileExists(t, path)
		}
	})

	t.Run("notes when Claude skill resolves into remembered repo", func(t *testing.T) {
		c, out := newCLI(t, false)
		repo := filepath.Join(c.home, "setup")
		claude := filepath.Join(repo, ".claude")
		require.NoError(t, os.MkdirAll(repo, 0o755))
		require.NoError(t, os.MkdirAll(claude, 0o755))
		require.NoError(t, os.Symlink(claude, filepath.Join(c.home, ".claude")))
		require.NoError(t, (&state.Local{Repo: repo}).Save(state.LocalPath(c.home)))
		require.NoError(t, c.run(context.Background(), []string{"skill", "install"}))
		assert.Equal(t, "~/.claude/skills/rigger/SKILL.md (in your setup repo: commit it with rigger sync)\n~/.agents/skills/rigger/SKILL.md\n", out.String())
		assert.FileExists(t, filepath.Join(claude, "skills", "rigger", "SKILL.md"))
	})

	t.Run("does not note sibling repo or unreadable state", func(t *testing.T) {
		c, out := newCLI(t, false)
		repo := filepath.Join(c.home, "setup")
		sibling := filepath.Join(c.home, "setup-old")
		claude := filepath.Join(repo, ".claude")
		require.NoError(t, os.MkdirAll(repo, 0o755))
		require.NoError(t, os.MkdirAll(claude, 0o755))
		require.NoError(t, os.MkdirAll(sibling, 0o755))
		require.NoError(t, os.Symlink(claude, filepath.Join(c.home, ".claude")))
		require.NoError(t, (&state.Local{Repo: sibling}).Save(state.LocalPath(c.home)))
		require.NoError(t, c.run(context.Background(), []string{"skill", "install"}))
		assert.NotContains(t, out.String(), "in your setup repo")

		c, out = newCLI(t, false)
		require.NoError(t, os.MkdirAll(filepath.Dir(state.LocalPath(c.home)), 0o755))
		require.NoError(t, os.WriteFile(state.LocalPath(c.home), []byte(": [invalid\n"), 0o600))
		require.NoError(t, c.run(context.Background(), []string{"skill", "install"}))
		assert.NotContains(t, out.String(), "in your setup repo")
	})

	t.Run("usage errors", func(t *testing.T) {
		for _, args := range [][]string{{"skill"}, {"skill", "other"}, {"skill", "install", "extra"}} {
			c, _ := newCLI(t, false)
			require.EqualError(t, c.run(context.Background(), args), "usage: rigger skill install [--force]")
		}
	})

	t.Run("foreign path is printed with tilde", func(t *testing.T) {
		c, _ := newCLI(t, false)
		foreignPath := skill.Paths(c.home)[0]
		testutil.WriteFile(t, foreignPath, "user file\n")
		err := c.run(context.Background(), []string{"skill", "install"})
		require.ErrorContains(t, err, "~/.claude/skills/rigger/SKILL.md: differs from the skill")
		assert.NoFileExists(t, skill.Paths(c.home)[1])
	})
}

func TestStatusAndApply(t *testing.T) {
	ctx := context.Background()
	repo := copyExample(t)
	c, out := newCLI(t, false)
	args := []string{"--repo", repo, "--host", "test-box", "--only", "git"}

	err := c.run(ctx, append([]string{"status"}, args...))
	var code exitCode
	require.True(t, errors.As(err, &code), "status exits 1 while something is missing: %v", err)
	assert.Contains(t, out.String(), "~/.gitconfig missing")

	out.Reset()
	require.NoError(t, c.run(ctx, append([]string{"apply", "--dry-run"}, args...)))
	assert.Contains(t, out.String(), "dry run: 1 component(s) would change")
	assert.NoFileExists(t, filepath.Join(c.home, ".gitconfig"))

	require.ErrorContains(t, c.run(ctx, append([]string{"apply"}, args...)), "pass --yes")

	out.Reset()
	require.NoError(t, c.run(ctx, append([]string{"apply", "--yes"}, args...)))
	assert.Equal(t, filepath.Join(repo, "git", ".gitconfig"), testutil.Readlink(t, filepath.Join(c.home, ".gitconfig")))
	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "hosts", "test-box.yaml")), "- git")

	// the host file now carries the selection: plain status works and is all ok
	out.Reset()
	require.NoError(t, c.run(ctx, []string{"status", "--repo", repo, "--host", "test-box"}))
	assert.Regexp(t, `(?m)^git\s+ok`, out.String())
}

func TestStatusShowsVars(t *testing.T) {
	tests := []struct {
		name       string
		manifest   string
		host       string
		want       string
		wantAbsent string
	}{
		{
			name:     "default",
			manifest: "vars:\n  CODE: ~/github.com\n",
			want:     "vars: CODE=~/github.com (manifest.yaml)",
		},
		{
			name:       "override",
			manifest:   "vars:\n  CODE: ~/github.com\n",
			host:       "vars:\n  CODE: ~/code\n",
			want:       "vars: CODE=~/code (hosts/box.yaml)",
			wantAbsent: "CODE=~/github.com",
		},
		{
			name:       "undeclared host var",
			host:       "vars:\n  EXTRA: ~/extra\n",
			want:       "warning: hosts/box.yaml: var EXTRA is not declared in manifest vars",
			wantAbsent: "vars: EXTRA=",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := copyExample(t)
			manifestPath := filepath.Join(repo, "manifest.yaml")
			manifestData, err := os.ReadFile(manifestPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(manifestPath, append([]byte(tt.manifest), manifestData...), 0o644))
			if tt.host != "" {
				testutil.WriteFile(t, filepath.Join(repo, "hosts", "box.yaml"), tt.host)
			}
			c, out := newCLI(t, false)
			err = c.run(context.Background(), []string{"status", "--repo", repo, "--host", "box", "--profile", "laptop", "--only", "git"})
			var code exitCode
			if errors.As(err, &code) {
				require.Equal(t, exitCode(1), code)
			} else {
				require.NoError(t, err)
			}
			assert.Contains(t, out.String(), tt.want)
			if tt.wantAbsent != "" {
				assert.NotContains(t, out.String(), tt.wantAbsent)
			}
		})
	}
}

func TestApplyNeedsProfileOnFirstRun(t *testing.T) {
	c, _ := newCLI(t, false)
	err := c.run(context.Background(), []string{"status", "--repo", copyExample(t), "--host", "new"})
	require.ErrorContains(t, err, "pass --profile (one of: laptop, server)")
}

func TestApplyConfirm(t *testing.T) {
	repo := copyExample(t)
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "h.yaml"), "profile: server\n")
	c, out := newCLI(t, true)
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "git"}))
	live := filepath.Join(c.home, ".gitconfig")
	require.NoError(t, os.Remove(live))
	testutil.WriteFile(t, live, "[user]\n  name = edited\n")
	out.Reset()
	c.in = strings.NewReader("n\n")
	err := c.run(context.Background(), []string{"apply", "--repo", repo, "--host", "h", "--only", "git"})
	require.ErrorContains(t, err, "cancelled")
	assert.Contains(t, out.String(), "apply 1 component(s)? [y/N]")
	assert.NotContains(t, out.String(), "is a real file now")
	assert.Equal(t, "[user]\n  name = edited\n", testutil.ReadFile(t, live))
}

func TestApplyAsksAboutReplacedLink(t *testing.T) {
	repo := copyExample(t)
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "h.yaml"), "profile: server\n")
	c, out := newCLI(t, true)
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "git"}))
	live := filepath.Join(c.home, ".gitconfig")
	require.NoError(t, os.Remove(live))
	testutil.WriteFile(t, live, "[user]\n  name = edited\n")
	out.Reset()
	c.in = strings.NewReader("y\nk\n")
	require.NoError(t, c.run(context.Background(), []string{"apply", "--repo", repo, "--host", "h", "--only", "git"}))
	assert.Contains(t, out.String(), "apply 1 component(s)? [y/N]")
	assert.Contains(t, out.String(), "choice [a/k/enter]: ")
	assert.Equal(t, filepath.Join(repo, "git", ".gitconfig"), testutil.Readlink(t, live))
	backups, err := filepath.Glob(filepath.Join(c.home, ".local", "state", "rigger", "backups", "*", ".gitconfig"))
	require.NoError(t, err)
	require.Len(t, backups, 1)
	assert.Contains(t, testutil.ReadFile(t, backups[0]), "name = edited")
}

func TestApplyYesLeavesReplacedLink(t *testing.T) {
	repo := copyExample(t)
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "h.yaml"), "profile: server\n")
	c, _ := newCLI(t, false)
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "git"}))
	live := filepath.Join(c.home, ".gitconfig")
	require.NoError(t, os.Remove(live))
	testutil.WriteFile(t, live, "[user]\n  name = edited\n")
	out := new(bytes.Buffer)
	c.out, c.err = out, out
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "git"}))
	assert.Contains(t, out.String(), "warning: ~/.gitconfig is a real file now")
	assert.Contains(t, out.String(), "left ~/.gitconfig as it is")
	assert.Equal(t, "[user]\n  name = edited\n", testutil.ReadFile(t, live))
	backups, err := filepath.Glob(filepath.Join(c.home, ".local", "state", "rigger", "backups", "*"))
	require.NoError(t, err)
	assert.Empty(t, backups)
}

func TestApplyFirstRunLinks(t *testing.T) {
	repo := copyExample(t)
	c, _ := newCLI(t, false)
	live := filepath.Join(c.home, ".gitconfig")
	testutil.WriteFile(t, live, "[user]\n  name = pre-existing\n")
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "new", "--only", "git"}))
	assert.Equal(t, filepath.Join(repo, "git", ".gitconfig"), testutil.Readlink(t, live))
	backups, err := filepath.Glob(filepath.Join(c.home, ".local", "state", "rigger", "backups", "*", ".gitconfig"))
	require.NoError(t, err)
	require.Len(t, backups, 1)
	assert.Contains(t, testutil.ReadFile(t, backups[0]), "name = pre-existing")
}

func TestApplyRegistersOverrideFilter(t *testing.T) {
	c, out := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop: {components: [base]}
components:
  - id: base
    group: system
    cmds: [{check: "true", run: "true"}]
  - id: config
    group: system
    links: [{src: settings.json, dst: ~/.settings.json}]
`)
	testutil.WriteFile(t, filepath.Join(repoDir, "settings.json"), "{\"model\":\"shared\"}\n")
	testutil.WriteFile(t, filepath.Join(repoDir, "hosts", "box.yaml"), "profile: laptop\noverrides:\n  settings.json:\n    model: opus\n")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "init"}} {
		require.NoError(t, exec.Command("git", append([]string{"-C", repoDir}, args...)...).Run())
	}
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repoDir, "--host", "box"}))
	assert.Contains(t, gitT(t, repoDir, "config", "--get", "filter.rigger.clean"), "filter clean --host 'box' %f")
	attrs, err := os.ReadFile(filepath.Join(repoDir, ".git", "info", "attributes"))
	require.NoError(t, err)
	assert.Contains(t, string(attrs), "settings.json filter=rigger")
	_ = out
}

func TestApplySaysSeedKept(t *testing.T) {
	repo := copyExample(t)
	testutil.WriteFile(t, filepath.Join(repo, "hosts", "h.yaml"), "profile: server\nadd: [tool-config]\n")
	c, out := newCLI(t, false)
	testutil.WriteFile(t, filepath.Join(c.home, ".config", "rigger", "secrets.env"), "TOOL_TOKEN=tok-123456\n")
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "tool-config"}))
	testutil.WriteFile(t, filepath.Join(repo, "tool", "config.toml"), "token = \"${TOOL_TOKEN}\"\ntheme = \"dark\"\n")
	live := filepath.Join(c.home, ".config", "tool", "config.toml")
	testutil.WriteFile(t, live, "token = \"tok-123456\"\ntheme = \"local\"\n")
	out.Reset()
	require.NoError(t, c.run(context.Background(), []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "tool-config"}))
	assert.Contains(t, out.String(), "both the template and live file changed; kept the live file")
	assert.Contains(t, testutil.ReadFile(t, live), "theme = \"local\"")
}

func TestInitClonesAndRemembers(t *testing.T) {
	ctx := context.Background()
	work := copyExample(t)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}

	c, out := newCLI(t, false)
	dir := filepath.Join(c.home, "setups", "mine")
	require.NoError(t, c.run(ctx, []string{"init", work, "--dir", dir}))
	assert.FileExists(t, filepath.Join(dir, "manifest.yaml"))
	assert.Contains(t, out.String(), "next: rigger apply --profile <laptop|server>")

	// the remembered repo is found from anywhere
	out.Reset()
	t.Chdir(t.TempDir())
	require.NoError(t, c.run(ctx, []string{"apply", "--dry-run", "--only", "git", "--host", "h"}))
	assert.Contains(t, out.String(), "dry run")
}

func TestInitRefusesACheckoutWithoutManifest(t *testing.T) {
	work := copyExample(t)
	bare := filepath.Join(t.TempDir(), "setup.git")
	for _, step := range []struct {
		dir  string
		args []string
	}{
		{work, []string{"init", "-q", "-b", "main"}},
		{work, []string{"add", "."}},
		{work, []string{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"}},
		{"", []string{"init", "-q", "--bare", bare}},
		{work, []string{"push", "-q", bare, "main"}},
		// the remote's HEAD names a branch that does not exist: the clone has an empty checkout
		{bare, []string{"symbolic-ref", "HEAD", "refs/heads/gone"}},
	} {
		cmd := exec.Command("git", step.args...)
		cmd.Dir = step.dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}

	c, _ := newCLI(t, false)
	dir := filepath.Join(c.home, "setup")
	err := c.run(context.Background(), []string{"init", bare, "--dir", dir})
	require.ErrorContains(t, err, "~/setup has no manifest.yaml (the clone was removed)")
	assert.NoFileExists(t, filepath.Join(c.home, ".config", "rigger", "state.yaml"), "a repo that is not one is not remembered")
	assert.NoDirExists(t, dir, "a retry clones afresh")

	// once the remote's HEAD is fixed, init works
	cmd := exec.Command("git", "symbolic-ref", "HEAD", "refs/heads/main")
	cmd.Dir = bare
	require.NoError(t, cmd.Run())
	require.NoError(t, c.run(context.Background(), []string{"init", bare, "--dir", dir, "--no-run"}))
	assert.FileExists(t, filepath.Join(dir, "manifest.yaml"))
}

func TestValidateFindsTheRepo(t *testing.T) {
	two := "version: 1\ngroups: [g]\ncomponents:\n  - {id: a, group: g, apt: [x]}\n  - {id: b, group: g, apt: [x]}\n"
	one := "version: 1\ngroups: [g]\nunmanaged: [sub]\ncomponents:\n  - {id: a, group: g, apt: [x]}\n"
	remembered := testutil.Tree(t, map[string]string{"manifest.yaml": two})
	checkout := testutil.Tree(t, map[string]string{"manifest.yaml": one, "sub/dir/keep": ""})
	empty := t.TempDir()
	const live, here = "2 components", "1 components"

	tests := map[string]struct {
		cwd  string
		args []string
		want string
	}{
		"no repo around: the remembered one":    {cwd: empty, want: live},
		"in a checkout: that one, not the live": {cwd: checkout, want: here},
		"in a checkout's subdirectory":          {cwd: filepath.Join(checkout, "sub", "dir"), want: here},
		"a path":                                {cwd: empty, args: []string{checkout}, want: here},
		"--repo":                                {cwd: checkout, args: []string{"--repo", remembered}, want: live},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			c, out := newCLI(t, false)
			l := &state.Local{Repo: remembered}
			require.NoError(t, l.Save(state.LocalPath(c.home)))
			t.Chdir(tt.cwd)
			require.NoError(t, c.run(context.Background(), append([]string{"validate"}, tt.args...)))
			assert.Contains(t, out.String(), tt.want)
		})
	}

	t.Run("a path and --repo", func(t *testing.T) {
		c, _ := newCLI(t, false)
		err := c.run(context.Background(), []string{"validate", checkout, "--repo", remembered})
		require.ErrorContains(t, err, "not both")
	})
	t.Run("nothing to find", func(t *testing.T) {
		c, _ := newCLI(t, false)
		t.Chdir(empty)
		require.ErrorIs(t, c.run(context.Background(), []string{"validate"}), repo.ErrNotFound)
	})
}

func TestSplitPositional(t *testing.T) {
	url, rest := splitPositional([]string{"--dir", "/x", "git@h:a/b", "--no-run"})
	assert.Equal(t, "git@h:a/b", url)
	assert.Equal(t, []string{"--dir", "/x", "--no-run"}, rest)
	url, _ = splitPositional([]string{"--no-run"})
	assert.Empty(t, url)
}

func TestAdoptSeedAndLink(t *testing.T) {
	ctx := context.Background()
	repo := copyExample(t)
	c, out := newCLI(t, false)
	secrets := filepath.Join(c.home, ".config", "rigger", "secrets.env")
	testutil.WriteFile(t, secrets, "TOOL_TOKEN=tok-123456\n")
	require.NoError(t, c.run(ctx, []string{"apply", "--yes", "--repo", repo, "--host", "h", "--only", "tool-config"}))

	live := filepath.Join(c.home, ".config", "tool", "config.toml")
	testutil.WriteFile(t, live, "token = \"tok-123456\"\ntheme = \"light\"\n")
	out.Reset()
	require.NoError(t, c.run(ctx, []string{"adopt", "~/.config/tool/config.toml", "--repo", repo, "--host", "h"}))
	assert.Contains(t, out.String(), "template tool/config.toml updated")
	assert.Equal(t, "token = \"${TOOL_TOKEN}\"\ntheme = \"light\"\n", testutil.ReadFile(t, filepath.Join(repo, "tool", "config.toml")))

	out.Reset()
	require.NoError(t, c.run(ctx, []string{"status", "--repo", repo, "--host", "h"}))
	assert.Regexp(t, `(?m)^tool-config\s+ok`, out.String())

	// a linked file that turned into a real copy is adopted and linked
	testutil.WriteFile(t, filepath.Join(c.home, ".gitconfig"), "[user]\n  name = mine\n")
	out.Reset()
	require.NoError(t, c.run(ctx, []string{"adopt", filepath.Join(c.home, ".gitconfig"), "--repo", repo, "--host", "h"}))
	assert.Contains(t, out.String(), "copied into git/.gitconfig and linked")
	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "git", ".gitconfig")), "name = mine")

	require.ErrorContains(t, c.run(ctx, []string{"adopt", "~/.unknown", "--repo", repo}), "not a seed or link of any component")
}

func TestAdoptJSONReportsSeedWarningAndLinkPath(t *testing.T) {
	ctx := context.Background()
	repoDir := copyExample(t)
	c, _ := newCLI(t, false)
	secrets := filepath.Join(c.home, ".config", "rigger", "secrets.env")
	testutil.WriteFile(t, secrets, "TOOL_TOKEN=tok-123456\n")
	require.NoError(t, c.run(ctx, []string{"apply", "--yes", "--repo", repoDir, "--host", "h", "--only", "tool-config"}))
	seedPath := filepath.Join(c.home, ".config", "tool", "config.toml")
	testutil.WriteFile(t, seedPath, "theme = \"light\"\n")
	linkPath := filepath.Join(c.home, ".gitconfig")
	testutil.WriteFile(t, linkPath, "[user]\n  name = mine\n")
	var stdout bytes.Buffer
	c.out = &stdout
	c.err = io.Discard
	err := c.run(ctx, []string{"adopt", "~/.config/tool/config.toml", linkPath, "--repo", repoDir, "--host", "h", "--json"})
	assertJSONExit(t, err, 0)
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	items := got["adopted"].([]any)
	require.Len(t, items, 2)
	seed := items[0].(map[string]any)
	assert.Equal(t, "~/.config/tool/config.toml", seed["path"])
	assert.Equal(t, "TOOL_TOKEN not found in the file, its placeholder is gone", seed["warning"])
	assertJSONFixtureFields(t, seed, "adopt-seed.json")
	link := items[1].(map[string]any)
	assert.Equal(t, "~/.gitconfig", link["path"])
	assert.Equal(t, "link", link["kind"])
	assertJSONFixtureFields(t, link, "adopt-link.json")
}

func TestMissingSecretsSaysWhere(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	got := missingSecrets("/home/u", []string{"A", "B"}, "components needing them are skipped")
	assert.Equal(t, "\nmissing secrets (components needing them are skipped): A, B\n"+
		"  add each to ~/.config/rigger/secrets.env as KEY=value (if you use 1Password, KEY=op://vault/item/field also works)\n", got)
	assert.Contains(t, missingSecrets("/home/u", []string{"A"}, ""), "\nmissing secrets: A\n")
}

func TestSyncJSONNamesMissingHostFile(t *testing.T) {
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	// two profiles, so no profile is picked for the machine and the selection fails too
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), "version: 1\nprofiles:\n  laptop:\n    components: []\n  server:\n    components: []\ncomponents: []\n")
	var stdout bytes.Buffer
	c.out, c.err = &stdout, io.Discard
	err := c.run(context.Background(), []string{"sync", "--repo", repoDir, "--host", "box", "--json"})
	assertJSONExit(t, err, 1)
	var record map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &record))
	errRecord := record["error"].(map[string]any)
	assert.Equal(t, "no_host", errRecord["kind"])
	assert.Contains(t, errRecord["message"], "hosts/box.yaml")
	assert.NotContains(t, errRecord["message"], "--profile")
}

func TestJSONScrubsTokenInCommandRecords(t *testing.T) {
	token := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	c, _ := newCLI(t, false)
	repoDir := filepath.Join(c.home, "setup")
	testutil.WriteFile(t, filepath.Join(repoDir, "manifest.yaml"), `version: 1
profiles:
  laptop: {components: [tool]}
components:
  - id: tool
    title: Tool
    group: system
    cmds: [{run: "tool login --token `+token+`", check: "false"}]
`)
	for _, args := range [][]string{
		{"apply", "--dry-run", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--json"},
		{"status", "--repo", repoDir, "--host", "box", "--profile", "laptop", "--json"},
	} {
		t.Run(args[0], func(t *testing.T) {
			var stdout bytes.Buffer
			c.out, c.err = &stdout, io.Discard
			assertJSONExit(t, c.run(context.Background(), args), 0)
			var record map[string]any
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &record))
			steps := fmt.Sprint(record["components"])
			assert.Contains(t, steps, "tool login", "the cmd's step is in the record")
			assert.NotContains(t, stdout.String(), token[4:])
			assert.Contains(t, stdout.String(), "[REDACTED]")
		})
	}
}
