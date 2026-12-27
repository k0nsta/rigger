package tests

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/k0nsta/rigger/internal/testutil"
)

// TestOwnedKeysAcrossMachines verifies that each clone can keep its own model value while
// ordinary shared settings continue to move through the same JSON file.
func TestOwnedKeysAcrossMachines(t *testing.T) {
	remote := overridesRemote(t)
	a := newMachine(t)
	repoA := filepath.Join(a.home, "setup")
	a.rigger(true, "init", remote, "--dir", repoA, "--no-run")
	setModelOwner(t, repoA, "a", "opus")
	a.rigger(true, "apply", "--yes", "--only", "settings", "--host", "a")
	a.rigger(true, "sync", "--yes", "--host", "a")

	// B clones after A's first sync, so its independent host file starts from the shared head.
	b := newMachine(t)
	repoB := filepath.Join(b.home, "setup")
	b.rigger(true, "init", remote, "--dir", repoB, "--no-run")
	setModelOwner(t, repoB, "b", "anthropic-sonnet")
	b.rigger(true, "apply", "--yes", "--only", "settings", "--host", "b")
	b.rigger(true, "sync", "--yes", "--host", "b")
	assert.Equal(t, "opus", setting(t, repoA, "model"))
	assert.Equal(t, "anthropic-sonnet", setting(t, repoB, "model"))

	// A changes a shared key and B pulls it. Its owned model stays local.
	setSetting(t, repoA, "theme", "night")
	a.rigger(true, "sync", "--yes", "--host", "a")
	b.rigger(true, "sync", "--yes", "--host", "b")
	assert.Equal(t, "night", setting(t, repoB, "theme"))
	assert.Equal(t, "anthropic-sonnet", setting(t, repoB, "model"))

	// B changes another shared key. A's pull must keep its live owned value too.
	setSetting(t, repoB, "theme", "light")
	b.rigger(true, "sync", "--yes", "--host", "b")
	a.rigger(true, "sync", "--yes", "--host", "a")
	assert.Equal(t, "light", setting(t, repoA, "theme"))
	assert.Equal(t, "opus", setting(t, repoA, "model"))
	assert.Equal(t, "anthropic-sonnet", setting(t, repoB, "model"))
	assert.NotContains(t, a.rigger(true, "status", "--host", "a"), "conflict")
	assert.NotContains(t, b.rigger(true, "status", "--host", "b"), "conflict")
}

func overridesRemote(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	testutil.WriteFile(t, filepath.Join(work, "manifest.yaml"), `version: 1
groups: [base]
profiles: {default: {description: default, components: [settings]}}
components:
  - id: settings
    title: Settings
    group: base
    links: [{src: settings.json, dst: ~/.config/settings.json}]
`)
	testutil.WriteFile(t, filepath.Join(work, "settings.json"), "{\n  \"theme\": \"system\"\n}\n")
	gitIn(t, work, "init", "-q", "-b", "main")
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "initial")
	bare := filepath.Join(t.TempDir(), "setup.git")
	gitIn(t, "", "clone", "-q", "--bare", work, bare)
	return bare
}

func setModelOwner(t *testing.T, repo, host, model string) {
	t.Helper()
	hostFile := filepath.Join(repo, "hosts", host+".yaml")
	data := "add: [settings]\noverrides:\n  settings.json:\n    model: " + model + "\n"
	testutil.WriteFile(t, hostFile, data)
	gitIn(t, repo, "add", "hosts/"+host+".yaml")
	gitIn(t, repo, "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "commit", "-q", "-m", "configure "+host)
}

func setting(t *testing.T, repo, key string) string {
	t.Helper()
	var values map[string]any
	require.NoError(t, json.Unmarshal([]byte(testutil.ReadFile(t, filepath.Join(repo, "settings.json"))), &values))
	value, ok := values[key].(string)
	require.True(t, ok, "setting %s missing from %#v", key, values)
	return value
}

func setSetting(t *testing.T, repo, key, value string) {
	t.Helper()
	path := filepath.Join(repo, "settings.json")
	var values map[string]any
	require.NoError(t, json.Unmarshal([]byte(testutil.ReadFile(t, path)), &values))
	values[key] = value
	data, err := json.MarshalIndent(values, "", "  ")
	require.NoError(t, err)
	testutil.WriteFile(t, path, string(data)+"\n")
}
