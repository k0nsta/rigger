package action

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/k0nsta/rigger/internal/sh"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type overrideRunner struct{ t *testing.T }

func (r overrideRunner) Run(ctx context.Context, c sh.Cmd) (sh.Result, error) {
	r.t.Helper()
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Dir = c.Dir
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			return sh.Result{}, err
		}
	}
	return sh.Result{Code: code, Output: string(out)}, nil
}

func TestOverrideApplySetsMissingKeyAndRestatsClean(t *testing.T) {
	repo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(repo, ".git"), 0o755))
	runGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("settings.json filter=rigger\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "settings.json"), []byte("{\"other\": true}\n"), 0o644))
	runGit(t, repo, "config", "user.name", "test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "filter.rigger.clean", `sed 's/.*/{}/'`)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "base")
	// This config models the host's clean filter for this focused Git status check.
	file := filepath.Join(repo, "settings.json")
	dst := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Symlink(file, dst); err != nil {
		t.Fatal(err)
	}
	o := Override{Repo: repo, Path: "settings.json", Src: file, Dst: dst, Values: map[string]any{"model": "opus"}}
	p, err := o.Probe()
	require.NoError(t, err)
	assert.Equal(t, Missing, p.Status)
	require.Equal(t, []string{"model"}, p.Keys)
	require.NoError(t, o.Apply(context.Background(), overrideRunner{t}, p))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"model": "opus"`)
	assert.Empty(t, runGitOutput(t, repo, "status", "--porcelain"))
}

func TestOverrideLeavesExistingDifferentValue(t *testing.T) {
	repo := t.TempDir()
	file := filepath.Join(repo, "settings.json")
	require.NoError(t, os.WriteFile(file, []byte("{\"model\": \"local\"}\n"), 0o644))
	o := Override{Repo: repo, Path: "settings.json", Src: file, Dst: file, Values: map[string]any{"model": "opus"}}
	p, err := o.Probe()
	require.NoError(t, err)
	assert.Equal(t, OK, p.Status)
	require.NoError(t, o.Apply(context.Background(), overrideRunner{t}, p))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "{\"model\": \"local\"}\n", string(data))
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}
