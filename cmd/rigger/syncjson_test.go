package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k0nsta/rigger/internal/jsonout"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/k0nsta/rigger/internal/testutil"
)

func TestSyncJSONAskerFileRounds(t *testing.T) {
	a := &syncJSONAsker{answers: map[string]string{}}
	commit, skip := a.DecideFiles([]syncer.Change{{Path: "a.txt", Code: " M"}, {Path: "b.txt", Code: "??"}})
	require.Empty(t, commit)
	require.Equal(t, []string{"a.txt", "b.txt"}, skip)
	err := a.AnswerError()
	require.ErrorIs(t, err, syncflow.ErrNeedAnswers)
	need, ok := err.(*syncNeedAnswers)
	require.True(t, ok)
	require.Len(t, need.Questions, 2)
	ids := []string{need.Questions[0]["id"].(string), need.Questions[1]["id"].(string)}
	a = &syncJSONAsker{answers: map[string]string{ids[0]: "commit", ids[1]: "skip"}, ctx: context.Background()}
	commit, skip = a.DecideFiles([]syncer.Change{{Path: "a.txt", Code: " M"}, {Path: "b.txt", Code: "??"}})
	require.Equal(t, []string{"a.txt"}, commit)
	require.Equal(t, []string{"b.txt"}, skip)
	require.NoError(t, a.AnswerError())
}

func TestSyncJSONAskerStrayRound(t *testing.T) {
	stray := syncer.Stray{Kind: "cask", Name: "zoom", Desc: "Video communication"}
	targets := []strayTarget{{File: "brew/apps.Brewfile", Profiles: []string{"personal"}, Here: true}, {File: "brew/dev.Brewfile"}}
	a := &syncJSONAsker{answers: map[string]string{}}
	target, ok := a.DecideStray(stray, targets)
	require.Equal(t, "later", target)
	require.True(t, ok)
	require.ErrorIs(t, a.AnswerError(), syncflow.ErrNeedAnswers)
	got, err := json.Marshal(a.questions)
	require.NoError(t, err)
	assert.JSONEq(t, `[{"id":"stray:cask:zoom","kind":"stray","text":"Video communication","options":[
		{"value":"apps","file":"brew/apps.Brewfile","profiles":["personal"],"here":true},
		{"value":"dev","file":"brew/dev.Brewfile","profiles":[],"here":false},
		{"value":"ignore"},{"value":"later"}]}]`, string(got))

	for answer, want := range map[string]string{"apps": "brew/apps.Brewfile", "ignore": "ignore", "later": "later"} {
		a = &syncJSONAsker{answers: map[string]string{"stray:cask:zoom": answer}}
		target, ok = a.DecideStray(stray, targets)
		assert.Equal(t, want, target)
		assert.True(t, ok)
		require.NoError(t, a.AnswerError())
	}

	a = &syncJSONAsker{answers: map[string]string{"stray:cask:zoom": "nope"}}
	a.DecideStray(stray, targets)
	need, isNeed := a.AnswerError().(*syncNeedAnswers)
	require.True(t, isNeed)
	assert.True(t, need.Invalid)
}

func runSyncJSON(t *testing.T, c *cli, args ...string) map[string]any {
	t.Helper()
	var stdout, stderr bytes.Buffer
	c.out, c.err = &stdout, &stderr
	args = append(args, "--json")
	err := c.run(context.Background(), args)
	var code exitCode
	require.ErrorAs(t, err, &code)
	require.NoError(t, json.Unmarshal(stdout.Bytes(), new(map[string]any)))
	var record map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &record), "stderr: %s", stderr.String())
	assert.Equal(t, exitCode(jsonout.ExitCode(record["state"].(string))), code)
	if len(args) > 0 && args[0] == "sync" {
		assert.NotEmpty(t, record["log"], "each sync round records its run log")
	}
	return record
}

func syncAnswerArgs(answers map[string]string) []string {
	b, _ := json.Marshal(answers)
	return []string{"sync", "--answers", string(b)}
}

func syncQuestions(t *testing.T, record map[string]any) []map[string]any {
	t.Helper()
	raw, ok := record["questions"].([]any)
	require.True(t, ok, "%#v", record)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}

func TestSyncJSONFileSkipAndNoPushRound(t *testing.T) {
	repo, _ := syncRepo(t)
	testutil.WriteFile(t, filepath.Join(repo, "zsh", ".zshrc"), "# local edit\n")
	c, _ := newCLI(t, false)
	base := []string{"sync", "--repo", repo, "--host", "box", "--no-push"}
	first := runSyncJSON(t, c, base...)
	require.Equal(t, "needs_answers", first["state"])
	questions := syncQuestions(t, first)
	require.Len(t, questions, 1)
	q := questions[0]
	require.Equal(t, "file", q["kind"])
	require.Equal(t, "zsh/.zshrc", q["path"])
	secondArgs := append(append([]string{}, base...), syncAnswerArgs(map[string]string{q["id"].(string): "skip"})[1:]...)
	second := runSyncJSON(t, c, secondArgs...)
	if second["state"] == "needs_answers" {
		answers := map[string]string{q["id"].(string): "skip"}
		for _, incoming := range syncQuestions(t, second) {
			answers[incoming["id"].(string)] = "later"
		}
		secondArgs = append(append([]string{}, base...), syncAnswerArgs(answers)[1:]...)
		second = runSyncJSON(t, c, secondArgs...)
	}
	require.Equal(t, "done", second["state"], "%#v", second)
	assert.Equal(t, []any{"zsh/.zshrc"}, second["uncommitted"])
	assert.Equal(t, false, second["pushed"])
	assert.Equal(t, float64(0), second["ahead"])
}

func TestSyncJSONPushLeavesNothingAhead(t *testing.T) {
	repo, _ := syncRepo(t)
	testutil.WriteFile(t, filepath.Join(repo, "zsh", ".zshrc"), "# local edit\n")
	c, _ := newCLI(t, false)
	answers := map[string]string{}
	var record map[string]any
	for range 5 {
		record = runSyncJSON(t, c, append([]string{"sync", "--repo", repo, "--host", "box"}, syncAnswerArgs(answers)[1:]...)...)
		if record["state"] != "needs_answers" {
			break
		}
		for _, q := range syncQuestions(t, record) {
			answers[q["id"].(string)] = "later"
			if q["kind"] == "file" {
				answers[q["id"].(string)] = "commit"
			}
		}
	}
	require.Equal(t, "done", record["state"], "%#v", record)
	assert.Equal(t, true, record["pushed"])
	assert.Equal(t, float64(0), record["ahead"], "a pushed commit is no longer ahead")
}

func TestSyncJSONErrorsNameTheirKindAndFix(t *testing.T) {
	failure := func(t *testing.T, repo string) map[string]any {
		t.Helper()
		c, _ := newCLI(t, false)
		record := runSyncJSON(t, c, "status", "--repo", repo, "--host", "box")
		if record["state"] == "done" {
			record = runSyncJSON(t, c, "sync", "--repo", repo, "--host", "box", "--no-push")
		}
		require.Equal(t, "error", record["state"], "%#v", record)
		return record["error"].(map[string]any)
	}
	t.Run("off the default branch", func(t *testing.T) {
		repo, _ := syncRepo(t)
		gitT(t, repo, "remote", "set-head", "origin", "main")
		gitT(t, repo, "switch", "-qc", "feature")
		got := failure(t, repo)
		assert.Equal(t, "off_default_branch", got["kind"])
		require.Len(t, got["fix"], 1)
		assert.Regexp(t, `^git -C \S+ switch main$`, got["fix"].([]any)[0])
	})
	t.Run("invalid overrides", func(t *testing.T) {
		repo, _ := syncRepo(t)
		hostFile := filepath.Join(repo, "hosts", "box.yaml")
		testutil.WriteFile(t, hostFile, testutil.ReadFile(t, hostFile)+"overrides:\n  nowhere.json:\n    model: opus\n")
		assert.Equal(t, "invalid_overrides", failure(t, repo)["kind"])
	})
	t.Run("conflict", func(t *testing.T) {
		repo, remote := syncRepo(t)
		other := filepath.Join(t.TempDir(), "other")
		gitT(t, "", "clone", "-q", remote, other)
		for dir, text := range map[string]string{repo: "# local\n", other: "# remote\n"} {
			testutil.WriteFile(t, filepath.Join(dir, "zsh", ".zshrc"), text)
			gitT(t, dir, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-qam", "edit")
		}
		gitT(t, other, "push", "-q", "origin", "main")
		got := failure(t, repo)
		assert.Equal(t, "conflict", got["kind"])
		assert.Equal(t, []any{"zsh/.zshrc"}, got["files"])
		require.Len(t, got["fix"], 4)
		assert.NotContains(t, got["fix"].([]any)[0], "<repo>")
	})
}

func TestSyncJSONKeysRound(t *testing.T) {
	repo, _ := syncRepo(t)
	manifestPath := filepath.Join(repo, "manifest.yaml")
	manifest := strings.Replace(testutil.ReadFile(t, manifestPath), "src: zsh/.zshrc, dst: ~/.zshrc}]", "src: zsh/.zshrc, dst: ~/.zshrc}, {src: settings.json, dst: ~/.settings.json}]", 1)
	testutil.WriteFile(t, manifestPath, manifest)
	gitT(t, repo, "add", "manifest.yaml")
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-q", "-m", "link settings")
	testutil.WriteFile(t, filepath.Join(repo, "settings.json"), `{"model":"fable"}`+"\n")
	gitT(t, repo, "add", "settings.json")
	gitT(t, repo, "-c", "user.name=box", "-c", "user.email=box@example.com", "commit", "-q", "-m", "settings")
	testutil.WriteFile(t, filepath.Join(repo, "settings.json"), `{"model":"opus"}`+"\n")
	c, _ := newCLI(t, false)
	base := []string{"sync", "--repo", repo, "--host", "box", "--no-push"}
	first := runSyncJSON(t, c, base...)
	require.Equal(t, "needs_answers", first["state"])
	q := syncQuestions(t, first)[0]
	require.Equal(t, "owned_key", q["kind"])
	args := append(append([]string{}, base...), syncAnswerArgs(map[string]string{q["id"].(string): "keep"})[1:]...)
	second := runSyncJSON(t, c, args...)
	if second["state"] == "needs_answers" {
		answers := map[string]string{q["id"].(string): "keep"}
		for _, next := range syncQuestions(t, second) {
			value := "later"
			if next["kind"] == "file" {
				value = "skip"
			}
			answers[next["id"].(string)] = value
		}
		args = append(append([]string{}, base...), syncAnswerArgs(answers)[1:]...)
		second = runSyncJSON(t, c, args...)
	}
	require.Equal(t, "done", second["state"], "%#v", second)
}

func TestSyncJSONLayoutsRound(t *testing.T) {
	repo, remote := layoutsRepo(t, "box")
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", remote, other)
	m := strings.Replace(testutil.ReadFile(t, filepath.Join(other, "manifest.yaml")), "[zsh, layouts]", "[zsh]", 1)
	m = m[:strings.Index(m, "  - {id: layouts")]
	testutil.WriteFile(t, filepath.Join(other, "manifest.yaml"), m)
	gitT(t, other, "rm", "-q", "-r", "app")
	gitT(t, other, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-qam", "remove layouts")
	gitT(t, other, "push", "-q", "origin", "main")
	testutil.WriteFile(t, filepath.Join(repo, "app", "layouts", "box", "window.json"), "{\"w\": 2}\n")
	c, _ := newCLI(t, false)
	base := []string{"sync", "--repo", repo, "--host", "box", "--no-push"}
	first := runSyncJSON(t, c, base...)
	require.Equal(t, "needs_answers", first["state"])
	q := syncQuestions(t, first)[0]
	if q["kind"] != "layouts" {
		t.Fatalf("expected retired layouts question, got %#v", first)
	}
	args := append(append([]string{}, base...), syncAnswerArgs(map[string]string{q["id"].(string): "drop"})[1:]...)
	second := runSyncJSON(t, c, args...)
	if second["state"] == "needs_answers" {
		answers := map[string]string{}
		for _, incoming := range syncQuestions(t, second) {
			answers[incoming["id"].(string)] = "later"
		}
		args = append(append([]string{}, base...), syncAnswerArgs(answers)[1:]...)
		second = runSyncJSON(t, c, args...)
	}
	require.Equal(t, "done", second["state"], "%#v", second)
}

func TestSyncJSONClashRound(t *testing.T) {
	repo, remote := syncRepo(t)
	path := filepath.Join(repo, "zsh", ".zshrc")
	testutil.WriteFile(t, path, "# local\n")
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", remote, other)
	testutil.WriteFile(t, filepath.Join(other, "zsh", ".zshrc"), "# remote\n")
	gitT(t, other, "add", "zsh/.zshrc")
	gitT(t, other, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-q", "-m", "remote edit")
	gitT(t, other, "push", "-q", "origin", "main")
	c, _ := newCLI(t, false)
	base := []string{"sync", "--repo", repo, "--host", "box", "--no-push"}
	first := runSyncJSON(t, c, base...)
	fileQuestion := syncQuestions(t, first)[0]
	args := append(append([]string{}, base...), syncAnswerArgs(map[string]string{fileQuestion["id"].(string): "skip"})[1:]...)
	second := runSyncJSON(t, c, args...)
	require.Equal(t, "needs_answers", second["state"])
	clashQuestion := syncQuestions(t, second)[0]
	require.Equal(t, "clash", clashQuestion["kind"])
	args = append(append([]string{}, base...), syncAnswerArgs(map[string]string{fileQuestion["id"].(string): "skip", clashQuestion["id"].(string): "discard"})[1:]...)
	third := runSyncJSON(t, c, args...)
	if third["state"] == "needs_answers" {
		answers := map[string]string{fileQuestion["id"].(string): "skip", clashQuestion["id"].(string): "discard"}
		for _, incoming := range syncQuestions(t, third) {
			answers[incoming["id"].(string)] = "later"
		}
		args = append(append([]string{}, base...), syncAnswerArgs(answers)[1:]...)
		third = runSyncJSON(t, c, args...)
	}
	require.Equal(t, "done", third["state"])
	assert.Equal(t, "# remote\n", testutil.ReadFile(t, path))
}

func TestSyncJSONClashAnswersArePerFile(t *testing.T) {
	repo, remote := syncRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", remote, other)
	for _, name := range []string{"zsh/.zshrc", "manifest.yaml"} {
		data := testutil.ReadFile(t, filepath.Join(other, name))
		testutil.WriteFile(t, filepath.Join(other, name), data+"# remote\n")
		testutil.WriteFile(t, filepath.Join(repo, name), data+"# local\n")
	}
	gitT(t, other, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-qam", "remote edits")
	gitT(t, other, "push", "-q", "origin", "main")
	c, _ := newCLI(t, false)
	base := []string{"sync", "--repo", repo, "--host", "box", "--no-push"}
	round := func(answers map[string]string) map[string]any {
		return runSyncJSON(t, c, append(append([]string{}, base...), syncAnswerArgs(answers)[1:]...)...)
	}
	answers := map[string]string{}
	for _, q := range syncQuestions(t, runSyncJSON(t, c, base...)) {
		answers[q["id"].(string)] = "skip"
	}
	ids := map[string]string{}
	for _, q := range syncQuestions(t, round(answers)) {
		require.Equal(t, "clash", q["kind"])
		ids[q["path"].(string)] = q["id"].(string)
	}
	require.Len(t, ids, 2)

	answers[ids["zsh/.zshrc"]] = "discard"
	require.Equal(t, "needs_answers", round(answers)["state"])
	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "zsh", ".zshrc")), "# local", "nothing is dropped while a question is open")

	answers[ids["manifest.yaml"]] = "keep"
	record := round(answers)
	require.Equal(t, "error", record["state"])
	failure := record["error"].(map[string]any)
	assert.Equal(t, "uncommitted", failure["kind"])
	assert.Equal(t, []any{"manifest.yaml"}, failure["files"], "only the kept file still blocks the pull")
	assert.NotContains(t, testutil.ReadFile(t, filepath.Join(repo, "zsh", ".zshrc")), "# local")
	assert.Contains(t, testutil.ReadFile(t, filepath.Join(repo, "manifest.yaml")), "# local")
}

func TestSyncJSONDroppedComponentsAreReported(t *testing.T) {
	repo, remote := syncRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", remote, other)
	manifestPath := filepath.Join(other, "manifest.yaml")
	data := testutil.ReadFile(t, manifestPath)
	data = strings.Replace(data, "components: [zsh, git]", "components: [zsh, git, lib, extra]", 1)
	data += "  - {id: lib, group: shell, cmds: [{check: \"false\", run: \"false\"}]}\n"
	data += "  - {id: extra, group: shell, requires: [lib], cmds: [{check: \"false\", run: \"false\"}]}\n"
	testutil.WriteFile(t, manifestPath, data)
	gitT(t, other, "add", "manifest.yaml")
	gitT(t, other, "-c", "user.name=o", "-c", "user.email=o@o", "commit", "-q", "-m", "add extra")
	gitT(t, other, "push", "-q", "origin", "main")
	c, _ := newCLI(t, false)
	base := []string{"sync", "--repo", repo, "--host", "box", "--no-push"}
	first := runSyncJSON(t, c, base...)
	require.Equal(t, "needs_answers", first["state"])
	questions := syncQuestions(t, first)
	answers := map[string]string{}
	for _, q := range questions {
		answers[q["id"].(string)] = "later"
	}
	answers["component:lib"] = "drop"
	answers["component:extra"] = "drop"
	args := append(append([]string{}, base...), syncAnswerArgs(answers)[1:]...)
	second := runSyncJSON(t, c, args...)
	require.Equal(t, "done", second["state"])
	assert.Equal(t, []any{"extra"}, second["dropped"])
	assert.Equal(t, []any{"lib"}, second["not_dropped"])
}

func TestSyncJSONAskerRejectsInvalidValueWithQuestions(t *testing.T) {
	a := &syncJSONAsker{answers: map[string]string{}}
	a.DecideFiles([]syncer.Change{{Path: "a.txt", Code: " M"}})
	first, ok := a.AnswerError().(*syncNeedAnswers)
	require.True(t, ok)
	id := first.Questions[0]["id"].(string)
	a = &syncJSONAsker{answers: map[string]string{id: "discard"}}
	a.DecideFiles([]syncer.Change{{Path: "a.txt", Code: " M"}})
	err := a.AnswerError()
	require.Error(t, err)
	need, ok := err.(*syncNeedAnswers)
	require.True(t, ok)
	require.True(t, need.Invalid)
	require.Len(t, need.Questions, 1)
}
