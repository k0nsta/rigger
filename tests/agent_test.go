package tests

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/k0nsta/rigger/internal/testutil"
)

// TestAgentSyncLoop exercises the no-terminal JSON interface from an agent's point of view.
// Run once with separate streams and once with stdout and stderr combined, as shell harnesses
// commonly capture either form.
func TestAgentSyncLoop(t *testing.T) {
	for _, combined := range []bool{false, true} {
		name := "separate streams"
		if combined {
			name = "combined streams"
		}
		t.Run(name, func(t *testing.T) {
			remote := agentRemote(t)
			m := newMachine(t)
			repo := filepath.Join(m.home, "setup")
			m.rigger(true, "init", remote, "--dir", repo, "--no-run")
			m.rigger(true, "apply", "--yes", "--host", "box")

			// These two changes let the agent commit one file while leaving the other out.
			testutil.WriteFile(t, filepath.Join(repo, "alpha", "config"), "alpha local\n")
			testutil.WriteFile(t, filepath.Join(repo, "beta", "config"), "beta local\n")

			base := []string{"sync", "--json", "--repo", repo, "--host", "box"}
			answers := map[string]string{}
			var sawPartial, sawIncoming bool
			var final map[string]any
			for round := 0; round < 5; round++ {
				args := append([]string{}, base...)
				if len(answers) > 0 {
					encoded, err := json.Marshal(answers)
					require.NoError(t, err)
					args = append(args, "--answers", string(encoded))
				}
				record, stdout, stderr, err := runAgentJSON(m, combined, args...)
				if combined {
					assert.Empty(t, stderr)
					assert.NotEmpty(t, stdout)
				} else {
					assert.NotEmpty(t, stdout)
				}
				final = record
				if round == 0 {
					addAgentComponent(t, remote)
				}
				if record["state"] == "done" {
					require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
					break
				}
				require.Equal(t, "needs_answers", record["state"], "%s\n%s", stdout, stderr)
				var questions []map[string]any
				for _, raw := range record["questions"].([]any) {
					questions = append(questions, raw.(map[string]any))
				}
				require.NotEmpty(t, questions)
				for _, q := range questions {
					id, kind := q["id"].(string), q["kind"].(string)
					switch kind {
					case "file":
						if !sawPartial {
							answers[id] = "commit"
							sawPartial = true
						} else {
							answers[id] = "skip"
						}
					case "component":
						answers[id] = "apply"
						sawIncoming = true
					default:
						t.Fatalf("unexpected question: %#v", q)
					}
				}
				if err != nil {
					// The needs_answers exit code is 3; it is expected until the loop completes.
					var exitErr *exec.ExitError
					require.True(t, errors.As(err, &exitErr), "unexpected command error: %v", err)
					assert.Equal(t, 3, exitErr.ExitCode())
				}
			}
			require.Equal(t, "done", final["state"])
			assert.Contains(t, final["applied"], "incoming")
			assert.True(t, sawPartial)
			assert.True(t, sawIncoming)
			assert.FileExists(t, filepath.Join(m.home, ".config", "agent", "config"))
			assert.Contains(t, testutil.ReadFile(t, filepath.Join(m.home, ".config", "agent", "config")), "incoming")
			assert.NotContains(t, gitIn(t, repo, "show", "HEAD:beta/config"), "beta local", "the skipped file is not committed")
		})
	}
}

func TestAgentSyncNeedsPersonForAskpass(t *testing.T) {
	remote := agentNeedsPersonRemote(t, `cmds: [{name: privileged, run: '"$SUDO_ASKPASS" prompt'}]`)
	m := newMachine(t)
	repo := filepath.Join(m.home, "setup")
	m.rigger(true, "init", remote, "--dir", repo, "--no-run")
	selectAgentComponents(t, repo)

	record, err := agentSyncUntilState(t, m, repo, "needs_person")
	requireAgentExit(t, err, 4)
	assert.Equal(t, "needs_person", record["state"])
	assert.Equal(t, true, record["pushed"])
	person := record["person"].([]any)
	require.Len(t, person, 1)
	assert.Equal(t, "sudo", person[0].(map[string]any)["needs"])
	assert.FileExists(t, filepath.Join(m.home, ".config", "agent", "rest"))
	assert.Contains(t, gitIn(t, repo, "show", "origin/main:hosts/box.yaml"), "add:")
}

func TestAgentSyncNeedsPersonForMissingSecret(t *testing.T) {
	remote := agentNeedsPersonRemote(t, `cmds: [{name: private, run: 'test -n "$TOKEN"', secrets: [TOKEN]}]`)
	m := newMachine(t)
	repo := filepath.Join(m.home, "setup")
	m.rigger(true, "init", remote, "--dir", repo, "--no-run")
	selectAgentComponents(t, repo)

	record, err := agentSyncUntilState(t, m, repo, "needs_person")
	requireAgentExit(t, err, 4)
	assert.Equal(t, "needs_person", record["state"])
	assert.Equal(t, true, record["pushed"])
	person := record["person"].([]any)
	require.Len(t, person, 1)
	assert.Equal(t, "secret", person[0].(map[string]any)["needs"])
	assert.Equal(t, []any{"TOKEN"}, person[0].(map[string]any)["keys"])
	assert.Equal(t, []any{"needs-person"}, record["left"], "a component skipped for its secret is left")
	assert.FileExists(t, filepath.Join(m.home, ".config", "agent", "rest"))
	assert.Contains(t, gitIn(t, repo, "show", "origin/main:hosts/box.yaml"), "add:")
}

func TestAgentSyncSIGTERMStopsCommandAndCanRetry(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "command-started")
	childPID := filepath.Join(t.TempDir(), "child.pid")
	run := `touch "` + marker + `"; sleep 30 & echo $! > "` + childPID + `"; wait`
	check := `test -f "` + marker + `"`
	remote := agentNeedsPersonRemote(t, `cmds: [{name: slow, check: '`+check+`', run: '`+run+`'}]`)
	m := newMachine(t)
	repo := filepath.Join(m.home, "setup")
	m.rigger(true, "init", remote, "--dir", repo, "--no-run")
	selectAgentComponents(t, repo)

	answerBytes, err := json.Marshal(map[string]string{"component:needs-person": "apply", "component:rest": "apply"})
	require.NoError(t, err)
	cmd := exec.Command(binary, "sync", "--json", "--repo", repo, "--host", "box", "--answers", string(answerBytes))
	cmd.Env, cmd.Dir = m.env(), m.home
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	require.NoError(t, cmd.Start())
	require.Eventually(t, func() bool {
		_, markerErr := os.Stat(marker)
		_, pidErr := os.Stat(childPID)
		return markerErr == nil && pidErr == nil
	}, 10*time.Second, 20*time.Millisecond, "slow command did not start")
	pidText := strings.TrimSpace(testutil.ReadFile(t, childPID))
	child, parseErr := strconv.Atoi(pidText)
	require.NoError(t, parseErr)
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	err = cmd.Wait()
	requireAgentExit(t, err, 4)
	record := decodeAgentRecord(t, output.String())
	assert.Equal(t, "needs_person", record["state"])
	assert.NotEmpty(t, record["log"])
	assertProcessGone(t, child)

	// The interrupted command left its check satisfied, so a fresh agent round is clean.
	record, _, _, err = runAgentJSON(m, false, "sync", "--json", "--repo", repo, "--host", "box", "--answers", string(answerBytes))
	require.NoError(t, err)
	assert.Equal(t, "done", record["state"])
}

func agentNeedsPersonRemote(t *testing.T, componentBody string) string {
	t.Helper()
	work := t.TempDir()
	manifest := `version: 1
groups: [base]
profiles: {default: {description: default, components: [needs-person, rest]}}
components:
  - id: needs-person
    title: Needs person
    group: base
    ` + componentBody + `
  - id: rest
    title: Rest
    group: base
    links: [{src: rest/config, dst: ~/.config/agent/rest}]
`
	testutil.WriteFile(t, filepath.Join(work, "manifest.yaml"), manifest)
	testutil.WriteFile(t, filepath.Join(work, "rest", "config"), "rest applied\n")
	gitIn(t, work, "init", "-q", "-b", "main")
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "initial")
	bare := filepath.Join(t.TempDir(), "setup.git")
	gitIn(t, "", "clone", "-q", "--bare", work, bare)
	return bare
}

func selectAgentComponents(t *testing.T, repo string) {
	t.Helper()
	host := filepath.Join(repo, "hosts", "box.yaml")
	testutil.WriteFile(t, host, "add: [needs-person, rest]\n")
	gitIn(t, repo, "add", "hosts/box.yaml")
	gitIn(t, repo, "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "commit", "-q", "-m", "select components")
}

func agentSyncUntilState(t *testing.T, m *machine, repo, want string) (map[string]any, error) {
	t.Helper()
	answers := map[string]string{}
	var record map[string]any
	var err error
	for i := 0; i < 4; i++ {
		args := []string{"sync", "--json", "--repo", repo, "--host", "box"}
		if len(answers) > 0 {
			data, marshalErr := json.Marshal(answers)
			require.NoError(t, marshalErr)
			args = append(args, "--answers", string(data))
		}
		record, _, _, err = runAgentJSON(m, false, args...)
		if record["state"] == want {
			return record, err
		}
		require.Equal(t, "needs_answers", record["state"])
		for _, raw := range record["questions"].([]any) {
			q := raw.(map[string]any)
			answers[q["id"].(string)] = "apply"
		}
	}
	t.Fatalf("sync did not reach %s: %#v", want, record)
	return nil, nil
}

func requireAgentExit(t *testing.T, err error, code int) {
	t.Helper()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, code, exitErr.ExitCode())
}

func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		err := syscall.Kill(pid, 0)
		return errors.Is(err, syscall.ESRCH)
	}, 5*time.Second, 20*time.Millisecond, "child process %d is still running", pid)
}

func agentRemote(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	testutil.WriteFile(t, filepath.Join(work, "manifest.yaml"), `version: 1
groups: [base]
profiles: {default: {description: default, components: [alpha, beta]}}
components:
  - id: alpha
    title: Alpha
    group: base
    links: [{src: alpha/config, dst: ~/.config/agent/alpha}]
  - id: beta
    title: Beta
    group: base
    links: [{src: beta/config, dst: ~/.config/agent/beta}]
`)
	testutil.WriteFile(t, filepath.Join(work, "alpha", "config"), "alpha initial\n")
	testutil.WriteFile(t, filepath.Join(work, "beta", "config"), "beta initial\n")
	gitIn(t, work, "init", "-q", "-b", "main")
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "initial")
	bare := filepath.Join(t.TempDir(), "setup.git")
	gitIn(t, "", "clone", "-q", "--bare", work, bare)
	return bare
}

func addAgentComponent(t *testing.T, remote string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "remote-work")
	gitIn(t, "", "clone", "-q", remote, work)
	manifest := testutil.ReadFile(t, filepath.Join(work, "manifest.yaml"))
	manifest = strings.Replace(manifest, "components: [alpha, beta]", "components: [alpha, beta, incoming]", 1)
	manifest += `  - id: incoming
    title: Incoming
    group: base
    links: [{src: incoming/config, dst: ~/.config/agent/config}]
`
	testutil.WriteFile(t, filepath.Join(work, "manifest.yaml"), manifest)
	testutil.WriteFile(t, filepath.Join(work, "incoming", "config"), "incoming component applied\n")
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "add incoming component")
	push := exec.Command("git", "push", "-q", "origin", "main")
	push.Dir = work
	push.Env = cleanGitConfigEnv()
	out, err := push.CombinedOutput()
	require.NoError(t, err, "git push: %s", out)
}

func cleanGitConfigEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_CONFIG_") {
			env = append(env, kv)
		}
	}
	return append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}

func runAgentJSON(m *machine, combined bool, args ...string) (map[string]any, string, string, error) {
	m.t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = m.env()
	cmd.Dir = m.home
	if combined {
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		err := cmd.Run()
		data := output.String()
		record := decodeAgentRecord(m.t, data)
		return record, data, "", err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return decodeAgentRecord(m.t, stdout.String()), stdout.String(), stderr.String(), err
}

func decodeAgentRecord(t *testing.T, data string) map[string]any {
	t.Helper()
	// With streams combined, progress messages from stderr precede the single stdout record.
	start := strings.LastIndex(data, "\n{")
	if start >= 0 {
		data = data[start+1:]
	} else {
		data = strings.TrimSpace(data)
	}
	dec := json.NewDecoder(strings.NewReader(data))
	var record map[string]any
	require.NoError(t, dec.Decode(&record), "invalid JSON output: %s", data)
	var extra any
	assert.Equal(t, io.EOF, dec.Decode(&extra), "expected exactly one JSON record: %s", data)
	return record
}

func TestAgentApplyNeedsPersonForAskpass(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root needs no askpass")
	}
	if _, err := os.Stat("/usr/bin/sudo"); err != nil {
		t.Skip("no sudo on this machine, so rigger starts no askpass")
	}
	remote := agentNeedsPersonRemote(t, `cmds: [{name: privileged, run: '"$SUDO_ASKPASS" prompt'}]`)
	m := newMachine(t)
	repo := filepath.Join(m.home, "setup")
	m.rigger(true, "init", remote, "--dir", repo, "--no-run")
	selectAgentComponents(t, repo)

	record, _, stderr, err := runAgentJSON(m, false, "apply", "--json", "--repo", repo, "--host", "box")
	requireAgentExit(t, err, 4)
	assert.Equal(t, "needs_person", record["state"], stderr)
	person := record["person"].([]any)
	require.Len(t, person, 1)
	assert.Equal(t, "sudo", person[0].(map[string]any)["needs"])
	assert.Equal(t, "needs-person", person[0].(map[string]any)["component"])
	assert.Equal(t, []any{"rest"}, record["applied"])
	assert.Equal(t, []any{}, record["left"])
}

func TestAgentApplyListsSkippedComponentAsLeft(t *testing.T) {
	remote := agentNeedsPersonRemote(t, `cmds: [{name: private, run: 'test -n "$TOKEN"', secrets: [TOKEN]}]`)
	m := newMachine(t)
	repo := filepath.Join(m.home, "setup")
	m.rigger(true, "init", remote, "--dir", repo, "--no-run")
	selectAgentComponents(t, repo)

	record, _, stderr, err := runAgentJSON(m, false, "apply", "--json", "--repo", repo, "--host", "box")
	requireAgentExit(t, err, 4)
	assert.Equal(t, "needs_person", record["state"], stderr)
	assert.Equal(t, []any{"rest"}, record["applied"])
	assert.Equal(t, []any{"needs-person"}, record["left"])
	assert.NotEmpty(t, record["log"])
}
