package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/k0nsta/rigger/internal/state"
	"github.com/k0nsta/rigger/internal/testutil"
)

const deltaManifest = `
version: 1
profiles:
  laptop:
    components: [a, b]
    exclude_packages: [big-cask]
components:
  - {id: a, group: g, cmds: [{run: "true"}]}
  - {id: b, group: g, cmds: [{run: "true"}]}
  - {id: c, group: g, cmds: [{run: "true"}]}
  - {id: d, group: g, cmds: [{run: "true"}]}
`

// open makes a session over a temp repo with manifest yaml and host "box".
func open(t *testing.T, manifestYAML string) *Session {
	t.Helper()
	repo := testutil.Tree(t, map[string]string{"manifest.yaml": manifestYAML})
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	s, err := Open(Options{Repo: repo, Host: "box", Home: home})
	require.NoError(t, err)
	return s
}

func TestOpenValidatesOverrideLinkAndTrackedPath(t *testing.T) {
	manifestYAML := "version: 1\ncomponents:\n  - id: cfg\n    group: g\n    links: [{src: claude, dst: ~/.claude}]\n"
	repo := testutil.Tree(t, map[string]string{"manifest.yaml": manifestYAML, "claude/settings.json": "{}\n", "hosts/box.yaml": "profile: x\noverrides:\n  claude/settings.json:\n    model: opus\n"})
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-qm", "init"}} {
		require.NoError(t, exec.Command("git", append([]string{"-C", repo}, args...)...).Run())
	}
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	_, err := Open(Options{Repo: repo, Host: "box", Home: home})
	require.NoError(t, err)
	bad := strings.ReplaceAll("profile: x\\noverrides:\\n  other.json:\\n    model: opus\\n", "\\n", "\n")
	require.NoError(t, os.WriteFile(state.HostPath(repo, "box"), []byte(bad), 0o644))
	_, err = Open(Options{Repo: repo, Host: "box", Home: home})
	require.ErrorContains(t, err, "invalid_overrides")
}

// reopen loads the same repo again (as another run, or another machine after a pull).
func reopen(t *testing.T, s *Session) *Session {
	t.Helper()
	again, err := Open(Options{Repo: s.Repo, Host: s.Host, Home: s.Home})
	require.NoError(t, err)
	return again
}

func TestHostFileStoresOnlyTheDifference(t *testing.T) {
	s := open(t, deltaManifest)
	sel, err := s.Select("laptop", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, sel.Picked)
	assert.True(t, sel.Exclude["big-cask"])

	// this machine: drops b, adds c, unpicks fx, wants big-cask after all
	sel.Picked = []string{"a", "c"}
	sel.Exclude = map[string]bool{"fx": true}
	require.NoError(t, s.Save(sel))

	hf, err := state.LoadHost(state.HostPath(s.Repo, "box"))
	require.NoError(t, err)
	assert.Equal(t, &state.HostFile{
		Profile:         "laptop",
		Add:             []string{"c"},
		Remove:          []string{"b"},
		ExcludePackages: []string{"fx"},
		IncludePackages: []string{"big-cask"},
	}, hf)

	again, err := reopen(t, s).Select("", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "c"}, again.Picked)
	assert.Equal(t, map[string]bool{"fx": true}, again.Exclude)
}

func TestOpenRemembersRepoWhenCwdIsAnotherCheckout(t *testing.T) {
	remembered := testutil.Tree(t, map[string]string{"manifest.yaml": deltaManifest})
	other := testutil.Tree(t, map[string]string{"manifest.yaml": deltaManifest})
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	l := &state.Local{Repo: remembered, Host: "box"}
	require.NoError(t, l.Save(state.LocalPath(home)))
	s, err := Open(Options{Home: home, Cwd: other})
	require.NoError(t, err)
	assert.Equal(t, remembered, s.Repo)
	assert.Equal(t, other, s.Elsewhere)
	assert.Empty(t, s.Engine.Env.PrevRepo, "using the remembered checkout is not a repo move")
}

func TestProfileAdditionsReachSavedHosts(t *testing.T) {
	s := open(t, deltaManifest)
	sel, err := s.Select("laptop", nil)
	require.NoError(t, err)
	require.NoError(t, s.Save(sel))

	// someone adds d to the profile and pulls on this machine
	updated := `
version: 1
profiles:
  laptop:
    components: [a, b, d]
components:
  - {id: a, group: g, cmds: [{run: "true"}]}
  - {id: b, group: g, cmds: [{run: "true"}]}
  - {id: c, group: g, cmds: [{run: "true"}]}
  - {id: d, group: g, cmds: [{run: "true"}]}
`
	testutil.WriteFile(t, filepath.Join(s.Repo, "manifest.yaml"), updated)
	got, err := reopen(t, s).Select("", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "d"}, got.Picked)
	assert.Empty(t, got.Exclude, "the profile dropped its default excludes, so they are gone here too")
}

func TestRemovedComponentsAreDropped(t *testing.T) {
	s := open(t, deltaManifest)
	testutil.WriteFile(t, state.HostPath(s.Repo, "box"), "profile: laptop\nadd: [c, gone]\n")
	got, err := reopen(t, s).Select("", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, got.Picked)
}

func TestLegacyFullListStillWorks(t *testing.T) {
	s := open(t, deltaManifest)
	testutil.WriteFile(t, state.HostPath(s.Repo, "box"), "profile: laptop\ncomponents: [a, d]\nexclude_packages: [fx]\n")
	got, err := reopen(t, s).Select("", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "d"}, got.Picked)
	assert.True(t, got.Exclude["fx"])
	assert.True(t, got.Exclude["big-cask"])
}

func TestSelectOnlyWithoutProfileSavesAdds(t *testing.T) {
	s := open(t, deltaManifest)
	sel, err := s.Select("", []string{"c"})
	require.NoError(t, err)
	require.NoError(t, s.Save(sel))
	data, err := os.ReadFile(state.HostPath(s.Repo, "box"))
	require.NoError(t, err)
	assert.Equal(t, "add:\n    - c\n", string(data))
}

func TestSanitizeHost(t *testing.T) {
	assert.Equal(t, "work-mac", sanitizeHost(" Work Mac "))
	assert.Equal(t, "macos-c30", sanitizeHost("MacOS-C30"))
	assert.Equal(t, "a-b", sanitizeHost("a.b"))
}

func TestNamingTheHostProfileKeepsHostChanges(t *testing.T) {
	s := open(t, deltaManifest)
	testutil.WriteFile(t, state.HostPath(s.Repo, "box"), "profile: laptop\nadd: [c]\nremove: [b]\nexclude_packages: [fx]\n")
	s = reopen(t, s)

	sel, err := s.Select("laptop", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "c"}, sel.Picked, "b stays removed, c stays added")
	assert.Equal(t, map[string]bool{"fx": true, "big-cask": true}, sel.Exclude)

	require.NoError(t, s.Save(sel))
	hf, err := state.LoadHost(state.HostPath(s.Repo, "box"))
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, hf.Remove, "a save does not lose the remove")
}

func TestSaveKeepsVars(t *testing.T) {
	s := open(t, deltaManifest)
	testutil.WriteFile(t, state.HostPath(s.Repo, "box"), "vars:\n  CODE: ~/code\n")
	s = reopen(t, s)
	sel, err := s.Select("", nil)
	require.NoError(t, err)
	require.NoError(t, s.Save(sel))
	hf, err := state.LoadHost(state.HostPath(s.Repo, "box"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"CODE": "~/code"}, hf.Vars)
}

func TestSetHostMergesVars(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{
		"manifest.yaml":     "version: 1\nvars:\n  CODE: ~/github.com\nprofiles: {}\ncomponents:\n  - id: a\n    group: g\n    cmds: [{run: \"true\"}]\n",
		"hosts/laptop.yaml": "vars:\n  CODE: ~/code\n",
	})
	home := t.TempDir()
	s, err := Open(Options{Repo: repo, Host: "box", Home: home})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "github.com"), s.Engine.Env.Vars["CODE"])

	got, err := s.SetHost("laptop")
	require.NoError(t, err)
	assert.Equal(t, "laptop", got)
	assert.Equal(t, filepath.Join(home, "code"), s.Engine.Env.Vars["CODE"])
	assert.Equal(t, "hosts/laptop.yaml", s.Engine.Env.VarSources["CODE"])
}

func TestHostVarsRefused(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{
		"manifest.yaml":  "version: 1\nprofiles: {}\ncomponents:\n  - id: a\n    group: g\n    cmds: [{run: \"true\"}]\n",
		"hosts/box.yaml": "vars:\n  CODE: relative\n",
	})
	_, err := Open(Options{Repo: repo, Host: "box", Home: t.TempDir()})
	require.ErrorContains(t, err, "hosts/box.yaml: vars: variable \"CODE\"")
}

func TestPrepareJSONStatusMarksFailedOpReferenceMissing(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
profiles:
  laptop: {components: [private]}
components:
  - id: private
    title: Private config
    group: system
    seeds:
      - src: private.template
        dst: ~/.private-config
        secrets: [TOKEN]
`,
		"private.template": "token=${TOKEN}\n",
	})
	home := t.TempDir()
	config := filepath.Join(home, ".config")
	t.Setenv("XDG_CONFIG_HOME", config)
	testutil.WriteFile(t, filepath.Join(config, "rigger", "secrets.env"), "TOKEN=op://vault/item/token\n")
	bin := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	testutil.WriteFile(t, filepath.Join(bin, "op"), "#!/bin/sh\nexit 1\n")
	require.NoError(t, os.Chmod(filepath.Join(bin, "op"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	s, err := Open(Options{Repo: repo, Host: "box", Home: home})
	require.NoError(t, err)
	sel, err := s.Select("laptop", nil)
	require.NoError(t, err)
	s.PrepareJSONStatus(context.Background(), sel)
	_, statuses, err := s.Plan(context.Background(), sel)
	require.NoError(t, err)
	assert.Equal(t, []string{"TOKEN"}, s.MissingSecrets(statuses))
	assert.Equal(t, "needs-secret", string(statuses[0].State))
}

func TestAdoptMessageUsesExpandedTarget(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
vars: {CODE: ~/code}
profiles: {}
components:
  - id: tool
    group: g
    links: [{src: files/x, dst: "${CODE}/x"}]
`,
		"files/x": "repo",
	})
	home := t.TempDir()
	s, err := Open(Options{Repo: repo, Host: "box", Home: home})
	require.NoError(t, err)
	target := filepath.Join(home, "code", "x")
	testutil.WriteFile(t, target, "live")
	result, err := s.Adopt(context.Background(), "~/code/x")
	require.NoError(t, err)
	assert.Contains(t, result.Message, "~/code/x copied into")
	assert.Equal(t, "link", result.Kind)
	assert.Empty(t, result.Warning)
}

func TestSetHostRejectsMergedDstCollision(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
vars:
  CODE: ~/code
  OTHER: ~/other
profiles: {}
components:
  - id: a
    group: g
    links: [{src: files/a, dst: "${CODE}/x"}]
  - id: b
    group: g
    links: [{src: files/b, dst: "${OTHER}/x/y"}]
`,
		"files/a":           "a",
		"files/b":           "b",
		"hosts/laptop.yaml": "vars:\n  OTHER: ~/code/x\n",
	})
	s, err := Open(Options{Repo: repo, Host: "box", Home: t.TempDir()})
	require.NoError(t, err)
	_, err = s.SetHost("laptop")
	require.ErrorContains(t, err, "dst")
	assert.Equal(t, "box", s.Host, "a rejected host does not replace the active host")
}

func TestSetHostRejectsLiteralHomeDstCollision(t *testing.T) {
	repo := testutil.Tree(t, map[string]string{
		"manifest.yaml": `version: 1
vars: {CODE: ~/other}
profiles: {}
components:
  - id: a
    group: g
    links: [{src: files/a, dst: ~/code/x}]
  - id: b
    group: g
    links: [{src: files/b, dst: "${CODE}/x"}]
`,
		"files/a":           "a",
		"files/b":           "b",
		"hosts/laptop.yaml": "vars:\n  CODE: ~/code\n",
	})
	s, err := Open(Options{Repo: repo, Host: "box", Home: t.TempDir()})
	require.NoError(t, err)
	_, err = s.SetHost("laptop")
	require.ErrorContains(t, err, "dst")
	assert.Equal(t, "box", s.Host, "a rejected host does not replace the active host")
}

const originManifest = `
version: 1
profiles:
  laptop:
    components: [a, b]
components:
  - {id: a, group: g, cmds: [{run: "true"}]}
  - {id: b, group: g, requires: [lib], cmds: [{run: "true"}]}
  - {id: c, group: g, cmds: [{run: "true"}]}
  - {id: lib, group: g, cmds: [{run: "true"}]}
`

func TestOrigin(t *testing.T) {
	s := open(t, originManifest)
	testutil.WriteFile(t, state.HostPath(s.Repo, "box"), "profile: laptop\nadd: [c]\n")
	s = reopen(t, s)
	sel, err := s.Select("", nil)
	require.NoError(t, err)
	res, err := s.Manifest.Resolve(s.Platform, sel.Picked)
	require.NoError(t, err)
	assert.Equal(t, "in profile laptop, which this machine uses", s.Origin(sel, res, "a"))
	assert.Equal(t, "added to this machine in hosts/box.yaml", s.Origin(sel, res, "c"))
	assert.Equal(t, "needed by b", s.Origin(sel, res, "lib"))
}

func TestDropFromHost(t *testing.T) {
	s := open(t, originManifest)
	testutil.WriteFile(t, state.HostPath(s.Repo, "box"), "profile: laptop\nadd: [c]\n")
	s = reopen(t, s)

	require.NoError(t, s.DropFromHost("a"), "a profile component joins remove")
	require.NoError(t, s.DropFromHost("c"), "a host addition leaves add")
	require.ErrorContains(t, s.DropFromHost("lib"), "lib is needed by b: drop that instead")

	hf, err := state.LoadHost(state.HostPath(s.Repo, "box"))
	require.NoError(t, err)
	assert.Equal(t, &state.HostFile{Profile: "laptop", Remove: []string{"a"}}, hf)
	sel, err := reopen(t, s).Select("", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, sel.Picked)
}
