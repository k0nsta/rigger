// Command rigger sets a machine up from a setup repo: it shows what will be installed and
// linked, lets you pick, installs, links everything back to the repo and keeps machines in sync.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/app"
	"github.com/k0nsta/rigger/internal/jsonout"
	"github.com/k0nsta/rigger/internal/manifest"
	"github.com/k0nsta/rigger/internal/repo"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/state"
	"github.com/k0nsta/rigger/internal/syncer"
	"github.com/k0nsta/rigger/internal/syncflow"
)

// version is set by goreleaser.
var version = "dev"

const usage = `usage: rigger [command] [flags]

  rigger     interactive installer for the remembered setup repo

commands:
  init URL   clone your setup repo (default ~/<git-host>/<repo-name>) and start the installer
  status     show what is installed and linked for this host (--json)
  apply      install and link the selection (--profile, --only, --yes, --dry-run, --json)
  sync       commit local changes, pull other machines', re-apply, push (--yes, --no-push, --json, --answers)
  adopt P    take a live seeded or linked file back into the repo (secrets become ${VAR}; --json)
  filter     git clean/smudge filter for per-host JSON overrides
  remote H   set up ssh host H: install rigger, clone the repo there, run the installer (--profile, --binary)
  skill      install the agent skill for Claude Code and Codex (install, --force)
  validate   check a setup repo's manifest.yaml (DIR, --repo, this checkout, or the remembered repo; --json)
  version    print the version

common flags: --repo DIR (or $RIGGER_REPO), --host NAME`

// cli carries the process streams so commands are testable.
type cli struct {
	out, err      io.Writer
	in            io.Reader
	isTTY         bool
	home          string // empty = $HOME
	jsonMode      bool
	jsonData      map[string]any
	jsonLog       string
	jsonSecrets   []string
	secretSources []*action.Secrets
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &cli{out: os.Stdout, err: os.Stderr, in: os.Stdin, isTTY: stdinIsTerminal()}
	if err := c.run(ctx, os.Args[1:]); err != nil {
		var exit exitCode
		if errors.As(err, &exit) {
			os.Exit(int(exit))
		}
		fmt.Fprintln(os.Stderr, "rigger:", err)
		os.Exit(1)
	}
}

// exitCode ends the process with a code and no message (status uses 1 for "not all ok").
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func (c *cli) run(ctx context.Context, args []string) error {
	for i, arg := range args {
		if arg == "--json" {
			return c.runJSON(ctx, args, i)
		}
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help" && args[0] != "--version" {
		if !c.isTTY {
			return errors.New(usage)
		}
		var f sessionFlags
		fs := newFlagSet("rigger", c.err)
		f.register(fs)
		if err := fs.Parse(args); err != nil {
			return err
		}
		return c.interactive(ctx, f)
	}
	switch args[0] {
	case "version", "--version":
		_, err := fmt.Fprintln(c.out, "rigger", version)
		return err
	case "validate":
		return c.validate(args[1:])
	case "askpass":
		return c.askpass(args[1:])
	case "filter":
		return c.filter(args[1:])
	case "init":
		return c.init(ctx, args[1:])
	case "status":
		return c.status(ctx, args[1:])
	case "apply":
		return c.apply(ctx, args[1:])
	case "sync":
		return c.sync(ctx, args[1:])
	case "remote":
		return c.remote(ctx, args[1:])
	case "adopt":
		return c.adopt(ctx, args[1:])
	case "skill":
		return c.skill(args[1:])
	case "help", "-h", "--help":
		_, err := fmt.Fprintln(c.out, usage)
		return err
	default:
		return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
	}
}

func (c *cli) runJSON(ctx context.Context, args []string, jsonIndex int) error {
	stdout := c.out
	clean := append([]string(nil), args[:jsonIndex]...)
	clean = append(clean, args[jsonIndex+1:]...)
	command := "rigger"
	if len(clean) > 0 && !strings.HasPrefix(clean[0], "-") {
		command = clean[0]
	}
	for _, a := range clean {
		if a == "--yes" {
			rec := jsonout.Record{Version: jsonout.Version, Command: command, State: jsonout.Error, Error: &jsonout.ErrorRecord{Kind: "usage", Message: "--json cannot be used with --yes"}}
			_, _ = fmt.Fprintln(stdout, rec.String())
			return exitCode(jsonout.ExitError)
		}
	}
	c.jsonMode = true
	c.jsonData = nil
	c.jsonLog = ""
	c.jsonSecrets = nil
	c.secretSources = nil
	c.out = c.err // progress and command text are human output, never JSON stdout
	err := c.run(ctx, clean)
	state := jsonout.Done
	var detail *jsonout.ErrorRecord
	var need *syncNeedAnswers
	if err != nil {
		if errors.As(err, &need) {
			state = jsonout.NeedsAnswers
			kind := "needs_answers"
			if need.Invalid {
				state = jsonout.Error
				kind = "invalid_answers"
			}
			c.jsonData = map[string]any{"step": need.step(), "questions": need.Questions}
			if need.Invalid {
				detail = &jsonout.ErrorRecord{Kind: kind, Message: err.Error()}
			}
		} else {
			var person syncflow.PersonRequired
			if errors.As(err, &person) {
				state = jsonout.NeedsPerson
			} else {
				state = jsonout.Error
				detail = jsonError(err)
			}
		}
	}
	for _, source := range c.secretSources {
		c.jsonSecrets = append(c.jsonSecrets, source.Values()...)
	}
	rec := jsonout.Record{Version: jsonout.Version, Command: command, State: state, Log: c.jsonLog, Error: detail, Data: c.jsonData, Secrets: c.jsonSecrets}
	_, writeErr := fmt.Fprintln(stdout, rec.String())
	c.out = stdout
	c.jsonMode = false
	if writeErr != nil {
		return writeErr
	}
	return exitCode(jsonout.ExitCode(state))
}

func (c *cli) rememberSecrets(s *app.Session) {
	if c.jsonMode && s != nil && s.Secrets != nil {
		c.secretSources = append(c.secretSources, s.Secrets)
	}
}

// fixableError carries the JSON error kind and the commands a person can run to fix it.
type fixableError struct {
	kind string
	fix  []string
	err  error
}

func (e *fixableError) Error() string { return e.err.Error() }

func (e *fixableError) Unwrap() error { return e.err }

func jsonError(err error) *jsonout.ErrorRecord {
	kind := "other"
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		kind = "other"
	}
	switch {
	case errors.Is(err, app.ErrBusy):
		kind = "busy"
	case errors.Is(err, app.ErrNoProfile):
		kind = "no_profile"
	case errors.Is(err, syncer.ErrConflict):
		kind = "conflict"
	case errors.Is(err, syncer.ErrUncommitted):
		kind = "uncommitted"
	case errors.Is(err, syncer.ErrRebaseInProgress):
		kind = "rebase_in_progress"
	case errors.Is(err, syncer.ErrLeak):
		kind = "leak"
	case strings.Contains(err.Error(), "no answer from the remote"):
		kind = "no_answer"
	case errors.Is(err, app.ErrInvalidOverrides):
		kind = jsonout.KindInvalidOverrides
	case errors.Is(err, app.ErrNoHost):
		kind = "no_host"
	case strings.Contains(err.Error(), "usage:") || strings.HasPrefix(err.Error(), "unknown command") || strings.Contains(err.Error(), "flag provided but not defined"):
		kind = "usage"
	}
	detail := &jsonout.ErrorRecord{Kind: kind, Message: err.Error()}
	var conflict *syncer.ConflictError
	if errors.As(err, &conflict) {
		detail.Files = conflict.Files
	}
	var fixable *fixableError
	if errors.As(err, &fixable) {
		detail.Kind, detail.Fix = fixable.kind, fixable.fix
	}
	var uncommitted *syncer.UncommittedError
	if errors.As(err, &uncommitted) {
		detail.Files = uncommitted.Files
	}
	var leak *syncer.LeakError
	if errors.As(err, &leak) {
		detail.File, detail.Rule = leak.File, leak.Rule
	}
	return detail
}

// validate checks the repo it is pointed at, else the checkout it runs in, else the remembered
// repo. Unlike a session it trusts the checkout: it only reads, and in a worktree the manifest
// being edited is that one.
func (c *cli) validate(args []string) error {
	fs := newFlagSet("validate", c.err)
	repoDir := fs.String("repo", "", "setup repo dir")
	path, rest := splitPositional(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if path != "" && *repoDir != "" {
		return errors.New("usage: rigger validate [DIR] or rigger validate --repo DIR, not both")
	}
	dir := path
	if dir == "" {
		var err error
		if dir, err = c.validateDir(*repoDir); err != nil {
			return err
		}
	}
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	if c.jsonMode {
		c.jsonData = map[string]any{"components": len(m.Components), "profiles": len(m.Profiles)}
		return nil
	}
	_, err = fmt.Fprintf(c.out, "%s: %d components, %d profiles, ok\n", manifest.FileName, len(m.Components), len(m.Profiles))
	return err
}

// validateDir finds the repo to validate when no path is given.
func (c *cli) validateDir(flagRepo string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir, _, err := repo.Discover(flagRepo, os.Getenv("RIGGER_REPO"), cwd, "")
	if !errors.Is(err, repo.ErrNotFound) {
		return dir, err
	}
	home := c.home
	if home == "" {
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	local, err := state.LoadLocal(state.LocalPath(home))
	if err != nil {
		return "", err
	}
	dir, _, err = repo.Discover("", "", "", local.Repo)
	return dir, err
}

// sessionFlags are shared by commands that open a session.
type sessionFlags struct {
	repo, host, profile, only string
}

func (f *sessionFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.repo, "repo", "", "setup repo dir")
	fs.StringVar(&f.host, "host", "", "host name for hosts/<name>.yaml")
	fs.StringVar(&f.profile, "profile", "", "profile to preselect")
	fs.StringVar(&f.only, "only", "", "comma-separated component ids (prerequisites are added)")
}

func (f *sessionFlags) open(home string) (*app.Session, app.Selection, error) {
	s, err := app.Open(app.Options{Repo: f.repo, Host: f.host, Home: home})
	if err != nil {
		return nil, app.Selection{}, err
	}
	var only []string
	if f.only != "" {
		only = strings.Split(f.only, ",")
	}
	sel, err := s.Select(f.profile, only)
	if errors.Is(err, app.ErrNoProfile) {
		err = fmt.Errorf("%w (one of: %s)", err, strings.Join(s.Profiles(), ", "))
	}
	return s, sel, err
}

func (c *cli) noteElsewhere(s *app.Session) {
	if s.Elsewhere != "" {
		fmt.Fprintf(c.err, "using the setup repo at %s (this is another checkout; pass --repo to use it)\n", sh.Tilde(s.Home, s.Repo))
	}
}

func newFlagSet(name string, out io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	return fs
}
