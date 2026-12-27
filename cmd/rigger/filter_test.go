package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterCleanAndSmudgeOwnedKeys(t *testing.T) {
	head := []byte("{\n  \"model\": \"shared\", \"theme\": \"dark\"\n}\n")
	live := []byte("{\n  \"model\": \"opus-long\", \"theme\": \"dark\"\n}\n")
	clean := filterClean(live, head, map[string]any{"model": "opus-long", "effortLevel": "high"})
	assert.Equal(t, string(head), string(clean), "owned key absent from HEAD is removed")
	smudged := filterSmudge(head, map[string]any{"model": "opus-long"})
	assert.Contains(t, string(smudged), `"model": "opus-long"`)
	assert.Contains(t, string(smudged), `"theme": "dark"`)
}

func TestRegisterFilterKeepsOwnedEditClean(t *testing.T) {
	repo := t.TempDir()
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		b, err := cmd.CombinedOutput()
		require.NoError(t, err, string(b))
		return string(b)
	}
	require.NoError(t, os.WriteFile(filepath.Join(repo, "settings.json"), []byte("{\"model\":\"shared\"}\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "hosts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "hosts", "box.yaml"), []byte("overrides:\n  settings.json:\n    model: opus-long\n"), 0o644))
	gitRun("init", "-q", "-b", "main")
	gitRun("add", "settings.json", "hosts/box.yaml")
	gitRun("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	binary, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, registerFilter(context.Background(), repo, "box", binary, map[string]map[string]any{"settings.json": {"model": "opus-long"}}, sh.NewExec(t.TempDir())))
	attrs, err := os.ReadFile(filepath.Join(repo, ".git", "info", "attributes"))
	require.NoError(t, err)
	assert.Contains(t, string(attrs), attributesStart+"\nsettings.json filter=rigger\n"+attributesEnd)
	assert.Contains(t, gitRun("config", "--get", "filter.rigger.clean"), "filter clean --host 'box' %f")
	t.Setenv("RIGGER_TEST_FILTER", "1")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "settings.json"), []byte("{\"model\":\"machine-specific-long\"}\n"), 0o644))
	filterEnv := []string{"RIGGER_TEST_FILTER=1"}
	sy := &syncer.Syncer{Repo: repo, Runner: sh.NewExec(t.TempDir(), filterEnv...)}
	require.NoError(t, sy.RestatOwned(context.Background(), []string{"settings.json"}))
	assert.Empty(t, gitRun("status", "--porcelain"), "clean filter makes an owned key equal to HEAD")
}

func TestFilterPassesInvalidOrUnownedDataThrough(t *testing.T) {
	data := []byte("not json\n")
	assert.Equal(t, data, filterClean(data, []byte("{}"), map[string]any{"model": "x"}))
	assert.Equal(t, data, filterSmudge(data, map[string]any{"model": "x"}))
	json := []byte("{ \"x\": 1 }\n")
	assert.Equal(t, json, filterClean(json, []byte("{}"), nil))
}
