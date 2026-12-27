// Package app wires a setup repo, local state, secrets and the engine into one session that
// the CLI and the TUI share.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/k0nsta/rigger/internal/action"
	"github.com/k0nsta/rigger/internal/askpass"
	"github.com/k0nsta/rigger/internal/engine"
	"github.com/k0nsta/rigger/internal/jsonkeys"
	"github.com/k0nsta/rigger/internal/manifest"
	"github.com/k0nsta/rigger/internal/repo"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/state"
)

// Options select the repo and host.
type Options struct {
	Repo string // --repo
	Host string // --host
	Home string // defaults to $HOME
	Cwd  string // defaults to the working dir
	// ExtraEnv is appended to every child's environment (last value wins; tests put fakes on PATH).
	ExtraEnv []string
}

// Session is everything one rigger run works with.
type Session struct {
	Home      string
	Repo      string
	Elsewhere string // a different checkout in cwd was skipped in favor of Repo
	Manifest  *manifest.Manifest
	Local     *state.Local
	LocalPath string
	Secrets   *action.Secrets
	Host      string
	// HostIsNew is true when no host name was remembered yet (the TUI asks for one).
	HostIsNew bool
	HostFile  *state.HostFile
	Platform  string
	Exec      *sh.Exec
	Engine    *engine.Engine
}

// Open finds the repo, loads the manifest and state, and builds the engine.
func Open(opts Options) (*Session, error) {
	home := opts.Home
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("home dir: %w", err)
		}
		home = h
	}
	cwd := opts.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	localPath := state.LocalPath(home)
	local, err := state.LoadLocal(localPath)
	if err != nil {
		return nil, err
	}
	repoDir, elsewhere, err := repo.Discover(opts.Repo, os.Getenv("RIGGER_REPO"), cwd, local.Repo)
	if err != nil {
		return nil, err
	}
	m, err := manifest.Load(repoDir)
	if err != nil {
		return nil, err
	}

	s := &Session{Home: home, Repo: repoDir, Elsewhere: elsewhere, Manifest: m, Local: local, LocalPath: localPath, Platform: runtime.GOOS}
	s.Host, s.HostIsNew = pickHost(opts.Host, local.Host)
	if s.HostFile, err = state.LoadHost(state.HostPath(repoDir, s.Host)); err != nil {
		return nil, err
	}

	s.Exec = sh.NewExec(home, append([]string{"RIGGER_REPO=" + repoDir}, opts.ExtraEnv...)...)
	s.Secrets, err = action.LoadSecrets(filepath.Join(state.ConfigDir(home), "secrets.env"), s.opRead)
	if err != nil {
		return nil, err
	}
	s.Engine = &engine.Engine{
		Manifest: m,
		Env: &action.Env{
			Home:       home,
			Repo:       repoDir,
			PrevRepo:   prevRepo(local.Repo, repoDir),
			BackupRoot: filepath.Join(home, ".local", "state", "rigger", "backups"),
		},
		Runner:    s.Exec,
		Secrets:   s.Secrets,
		Local:     local,
		Platform:  s.Platform,
		Host:      s.Host,
		AppPaths:  action.DefaultAppPaths(home),
		Overrides: hostOverrides(s.HostFile),
	}
	if err := s.mergeHostVars(s.Host, s.HostFile); err != nil {
		return nil, err
	}
	if err := s.validateOverrides(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) validateOverrides() error {
	if s.HostFile == nil {
		return nil
	}
	for path, keys := range s.HostFile.Overrides {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(path)))
		if path == "" || clean != path || filepath.IsAbs(path) || clean == ".." || strings.HasPrefix(clean, "../") || !strings.HasSuffix(clean, ".json") {
			return fmt.Errorf("%w: hosts/%s.yaml: invalid path %q", ErrInvalidOverrides, s.Host, path)
		}
		linked := false
		for _, component := range s.Manifest.Components {
			for _, link := range component.Links {
				src := filepath.ToSlash(filepath.Clean(filepath.FromSlash(link.Src)))
				if clean == src || strings.HasPrefix(clean, strings.TrimSuffix(src, "/")+"/") {
					linked = true
				}
			}
		}
		if !linked {
			return fmt.Errorf("%w: hosts/%s.yaml: %s is not under a links entry", ErrInvalidOverrides, s.Host, path)
		}
		res, err := s.Exec.Run(context.Background(), sh.Cmd{Path: "git", Args: []string{"-C", s.Repo, "ls-files", "--error-unmatch", "--", path}})
		if err != nil || res.Code != 0 {
			return fmt.Errorf("%w: hosts/%s.yaml: %s is not tracked", ErrInvalidOverrides, s.Host, path)
		}
		for key, value := range keys {
			if _, _, err := jsonkeys.Get([]byte("{}"), key); err != nil {
				return fmt.Errorf("%w: hosts/%s.yaml: %s key %q: %w", ErrInvalidOverrides, s.Host, path, key, err)
			}
			encoded, err := json.Marshal(value)
			if err != nil || !json.Valid(encoded) {
				return fmt.Errorf("%w: hosts/%s.yaml: %s key %q is not a JSON value", ErrInvalidOverrides, s.Host, path, key)
			}
		}
	}
	return nil
}

// prevRepo is the remembered repo path when the repo in use lives elsewhere.
func prevRepo(remembered, current string) string {
	if remembered == "" || filepath.Clean(remembered) == filepath.Clean(current) {
		return ""
	}
	return remembered
}

func pickHost(flag, remembered string) (string, bool) {
	switch {
	case flag != "":
		return sanitizeHost(flag), remembered == ""
	case remembered != "":
		return remembered, false
	}
	h, _ := os.Hostname()
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	if h == "" {
		h = "machine"
	}
	return sanitizeHost(h), true
}

// sanitizeHost makes a host name safe as a file name.
func sanitizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	var b strings.Builder
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// SetHost changes the host name (first run), reloads its host file and returns the stored name.
func (s *Session) SetHost(name string) (string, error) {
	name = sanitizeHost(name)
	if name == "" {
		return "", errors.New("host name is empty")
	}
	hf, err := state.LoadHost(state.HostPath(s.Repo, name))
	if err != nil {
		return "", err
	}
	if err := s.mergeHostVars(name, hf); err != nil {
		return "", err
	}
	s.Host, s.HostFile, s.Engine.Host = name, hf, name
	s.Engine.Overrides = hostOverrides(hf)
	return name, nil
}

func hostOverrides(hf *state.HostFile) map[string]map[string]any {
	if hf == nil {
		return nil
	}
	return hf.Overrides
}

// mergeHostVars validates host overrides, validates destinations with the effective values,
// and installs the expanded values and their source files in the action environment.
func (s *Session) mergeHostVars(host string, hf *state.HostFile) error {
	vars := make(map[string]string, len(s.Manifest.Vars))
	rawVars := make(map[string]string, len(s.Manifest.Vars))
	sources := make(map[string]string, len(s.Manifest.Vars))
	for name, value := range s.Manifest.Vars {
		rawVars[name] = value
		vars[name] = manifest.ExpandHome(value, s.Home)
		sources[name] = manifest.FileName
	}
	if hf != nil {
		for name, value := range hf.Vars {
			if err := manifest.CheckVar(name, value); err != nil {
				return fmt.Errorf("hosts/%s.yaml: vars: %w", host, err)
			}
			rawVars[name] = value
			vars[name] = manifest.ExpandHome(value, s.Home)
			sources[name] = fmt.Sprintf("hosts/%s.yaml", host)
		}
	}

	// Validate raw merged values so ~/ destinations can be compared using the same home marker,
	// including when one destination uses a variable and the other writes ~/ literally.
	merged := *s.Manifest
	merged.Vars = rawVars
	if err := merged.Validate(s.Repo); err != nil {
		return fmt.Errorf("hosts/%s.yaml: %w", host, err)
	}
	s.Engine.Env.Vars, s.Engine.Env.VarSources = vars, sources
	return nil
}

func (s *Session) opRead(ctx context.Context, ref string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.Exec.Run(ctx, sh.Cmd{Path: "op", Args: []string{"read", ref}})
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", fmt.Errorf("op read failed: %s", strings.TrimSpace(res.Output))
	}
	return res.Output, nil
}

// PrepareJSONStatus resolves selected 1Password references before probing. References that
// cannot be read are treated like missing secrets so status can report the affected components.
func (s *Session) PrepareJSONStatus(ctx context.Context, sel Selection) {
	wanted := map[string]bool{}
	res, err := s.Manifest.Resolve(s.Platform, sel.Picked)
	if err != nil {
		return
	}
	for _, id := range res.Order {
		component := s.Manifest.Component(id)
		for _, seed := range component.Seeds {
			for _, key := range seed.Secrets {
				wanted[key] = true
			}
		}
		for _, cmd := range component.Cmds {
			for _, key := range cmd.Secrets {
				wanted[key] = true
			}
		}
	}
	for key := range wanted {
		if !s.Secrets.Has(key) {
			continue
		}
		if _, err := s.Secrets.Get(ctx, key); err != nil {
			s.Secrets.Unset(key)
		}
	}
}

// Selection is what to run: picked components and unpicked packages.
type Selection struct {
	Profile string
	Picked  []string
	Exclude map[string]bool
	// OneOff is an --only run on a host that already has a selection: Save keeps the host file.
	OneOff bool
}

// ErrInvalidOverrides means the host file overrides a JSON key rigger cannot keep per machine.
var ErrInvalidOverrides = errors.New("invalid_overrides")

// ErrNoHost means this machine has no hosts/<name>.yaml.
var ErrNoHost = errors.New("does not exist yet")

// ErrNoProfile means neither a profile, --only, nor a host file says what to install.
var ErrNoProfile = errors.New("no selection for this host yet: pass --profile")

// Select resolves the selection: --only, else the host file (when --profile is empty or its
// profile), else --profile, else the only profile. A host file is applied on top of its
// profile, so components later added to the profile appear.
func (s *Session) Select(profile string, only []string) (Selection, error) {
	sel := Selection{Exclude: map[string]bool{}}
	hf := s.HostFile
	switch {
	case len(only) > 0:
		if profile != "" {
			if _, err := s.Manifest.ExpandProfile(profile); err != nil {
				return sel, err
			}
		}
		sel.Picked = only
		sel.Profile = profile
		if hf != nil {
			sel.OneOff = true
			if profile == "" {
				sel.Profile = hf.Profile
			}
			sel.Exclude = s.hostExcludes(sel.Profile, hf)
		}
		return sel, nil
	case hf != nil && (profile == "" || profile == hf.Profile):
		// naming the host's own profile keeps its adds and removes: it names the base, not a reset
		picked, err := s.hostPicked(hf)
		if err != nil {
			return sel, err
		}
		sel.Profile, sel.Picked = hf.Profile, picked
		sel.Exclude = s.hostExcludes(hf.Profile, hf)
		return sel, nil
	case profile == "" && len(s.Manifest.Profiles) == 1:
		for name := range s.Manifest.Profiles {
			profile = name
		}
	case profile == "":
		return sel, ErrNoProfile
	}
	ids, err := s.Manifest.ExpandProfile(profile)
	if err != nil {
		return sel, err
	}
	sel.Profile, sel.Picked = profile, ids
	addAll(sel.Exclude, s.Manifest.ProfileExcludePackages(profile))
	return sel, nil
}

// hostPicked is the profile's components plus Add minus Remove (or the legacy full list).
func (s *Session) hostPicked(hf *state.HostFile) ([]string, error) {
	if len(hf.Components) > 0 {
		return s.known(hf.Components), nil
	}
	var base []string
	if hf.Profile != "" {
		ids, err := s.Manifest.ExpandProfile(hf.Profile)
		if err != nil {
			return nil, fmt.Errorf("hosts/%s.yaml: %w", s.Host, err)
		}
		base = ids
	}
	removed := map[string]bool{}
	for _, id := range hf.Remove {
		removed[id] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, id := range append(base, hf.Add...) {
		if !removed[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return s.known(out), nil
}

// known drops ids the manifest no longer has (a component was renamed or removed).
func (s *Session) known(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if s.Manifest.Component(id) != nil {
			out = append(out, id)
		}
	}
	return out
}

// hostExcludes is the profile's default package excludes plus the host's, minus its includes.
func (s *Session) hostExcludes(profile string, hf *state.HostFile) map[string]bool {
	ex := map[string]bool{}
	if profile != "" {
		addAll(ex, s.Manifest.ProfileExcludePackages(profile))
	}
	addAll(ex, hf.ExcludePackages)
	for _, p := range hf.IncludePackages {
		delete(ex, p)
	}
	return ex
}

// Profiles lists profile names sorted.
func (s *Session) Profiles() []string {
	names := make([]string, 0, len(s.Manifest.Profiles))
	for n := range s.Manifest.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Plan resolves and probes a selection.
func (s *Session) Plan(ctx context.Context, sel Selection) (manifest.Resolution, []engine.ComponentStatus, error) {
	res, err := s.Manifest.Resolve(s.Platform, sel.Picked)
	if err != nil {
		return res, nil, err
	}
	statuses, err := s.Engine.Probe(ctx, res, sel.Exclude)
	return res, statuses, err
}

// Save remembers the repo, host and seed hashes locally and writes the host file as the
// difference between the selection and its profile (not for a one-off --only run).
func (s *Session) Save(sel Selection) error {
	s.Local.Repo, s.Local.Host = s.Repo, s.Host
	if err := s.Local.Save(s.LocalPath); err != nil {
		return err
	}
	if sel.OneOff {
		return nil
	}
	hf, err := s.hostDelta(sel)
	if err != nil {
		return err
	}
	if s.HostFile != nil {
		hf.IgnorePackages = s.HostFile.IgnorePackages
		hf.Vars = s.HostFile.Vars
		hf.Overrides = s.HostFile.Overrides
	}
	if err := hf.Save(state.HostPath(s.Repo, s.Host)); err != nil {
		return err
	}
	s.HostFile = hf
	return nil
}

// Origin says why id is in the selection: a prerequisite, a host addition or its profile.
func (s *Session) Origin(sel Selection, res manifest.Resolution, id string) string {
	if by := res.AddedBecause[id]; by != "" {
		return "needed by " + by
	}
	hostFile := fmt.Sprintf("hosts/%s.yaml", s.Host)
	if hf := s.HostFile; hf != nil {
		if slices.Contains(hf.Components, id) {
			return "selected on this machine in " + hostFile
		}
		if slices.Contains(hf.Add, id) {
			return "added to this machine in " + hostFile
		}
	}
	if sel.Profile != "" {
		if ids, err := s.Manifest.ExpandProfile(sel.Profile); err == nil && slices.Contains(ids, id) {
			return "in profile " + sel.Profile + ", which this machine uses"
		}
	}
	return ""
}

// DropFromHost unpicks id on this host for good: it leaves the host's additions, or joins
// its removes when the profile brings it. A component another picked one requires stays.
func (s *Session) DropFromHost(id string) error {
	hf := s.HostFile
	if hf == nil {
		return fmt.Errorf("hosts/%s.yaml %w", s.Host, ErrNoHost)
	}
	isID := func(c string) bool { return c == id }
	next := *hf
	next.Components = slices.DeleteFunc(slices.Clone(hf.Components), isID)
	next.Add = slices.DeleteFunc(slices.Clone(hf.Add), isID)
	if len(next.Components) == 0 && hf.Profile != "" && !slices.Contains(hf.Remove, id) {
		if ids, err := s.Manifest.ExpandProfile(hf.Profile); err == nil && slices.Contains(ids, id) {
			next.Remove = append(slices.Clone(hf.Remove), id)
		}
	}
	picked, err := s.hostPicked(&next)
	if err != nil {
		return err
	}
	res, err := s.Manifest.Resolve(s.Platform, picked)
	if err != nil {
		return err
	}
	if by := res.AddedBecause[id]; by != "" {
		return fmt.Errorf("%s is needed by %s: drop that instead", id, by)
	}
	if slices.Contains(res.Order, id) {
		return fmt.Errorf("%s could not be dropped from hosts/%s.yaml", id, s.Host)
	}
	if err := next.Save(state.HostPath(s.Repo, s.Host)); err != nil {
		return err
	}
	s.HostFile = &next
	return nil
}

func (s *Session) hostDelta(sel Selection) (*state.HostFile, error) {
	hf := &state.HostFile{Profile: sel.Profile}
	var base []string
	var baseExclude []string
	if sel.Profile != "" {
		ids, err := s.Manifest.ExpandProfile(sel.Profile)
		if err != nil {
			return nil, err
		}
		base, baseExclude = ids, s.Manifest.ProfileExcludePackages(sel.Profile)
	}
	inBase := setOf(base)
	picked := setOf(sel.Picked)
	for _, id := range sel.Picked {
		if !inBase[id] {
			hf.Add = append(hf.Add, id)
		}
	}
	for _, id := range base {
		if !picked[id] {
			hf.Remove = append(hf.Remove, id)
		}
	}
	defaults := setOf(baseExclude)
	for pkg, on := range sel.Exclude {
		if on && !defaults[pkg] {
			hf.ExcludePackages = append(hf.ExcludePackages, pkg)
		}
	}
	for _, pkg := range baseExclude {
		if !sel.Exclude[pkg] {
			hf.IncludePackages = append(hf.IncludePackages, pkg)
		}
	}
	sort.Strings(hf.ExcludePackages)
	sort.Strings(hf.IncludePackages)
	return hf, nil
}

func setOf(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, i := range items {
		m[i] = true
	}
	return m
}

func addAll(set map[string]bool, items []string) {
	for _, i := range items {
		set[i] = true
	}
}

// Apply runs the engine.
func (s *Session) Apply(ctx context.Context, statuses []engine.ComponentStatus, d engine.Decisions, emit func(engine.Event)) []engine.Outcome {
	return s.Engine.Apply(ctx, statuses, d, emit)
}

// MissingSecrets lists secrets the statuses need that are not set.
func (s *Session) MissingSecrets(statuses []engine.ComponentStatus) []string {
	return engine.MissingSecrets(statuses, s.Secrets)
}

// SetSecret stores a secret in the local secrets file.
func (s *Session) SetSecret(key, value string) error { return s.Secrets.Set(key, value) }

// ManualItem is a file the user moves by hand, with whether it exists here.
type ManualItem struct {
	Path, Note string
	Exists     bool
}

// Manual checks the manifest's manual list on this machine.
func (s *Session) Manual() []ManualItem {
	out := make([]ManualItem, 0, len(s.Manifest.Manual))
	for _, m := range s.Manifest.Manual {
		_, err := os.Stat(manifest.ExpandHome(m.Path, s.Home))
		out = append(out, ManualItem{Path: m.Path, Note: m.Note, Exists: err == nil})
	}
	return out
}

// PlatformComponents returns the components that run here, in manifest order.
func (s *Session) PlatformComponents() []*manifest.Component {
	var out []*manifest.Component
	for _, id := range s.Manifest.PlatformComponents(s.Platform) {
		out = append(out, s.Manifest.Component(id))
	}
	return out
}

// AdoptResult describes the change made while taking a live file back into the repo.
type AdoptResult struct {
	Path      string `json:"path"`
	Component string `json:"component"`
	Kind      string `json:"kind"`
	Message   string `json:"message"`
	Warning   string `json:"warning,omitempty"`
}

// Adopt takes a live file back into the setup repo and reports any warning separately.
func (s *Session) Adopt(ctx context.Context, path string) (AdoptResult, error) {
	abs, err := filepath.Abs(manifest.ExpandHome(path, s.Home))
	if err != nil {
		return AdoptResult{}, err
	}
	env := s.Engine.Env
	for _, c := range s.Manifest.Components {
		for _, sd := range c.Seeds {
			seed := action.NewSeed(env, sd)
			if seed.Dst != abs {
				continue
			}
			hash, unmatched, err := seed.Adopt(ctx, s.Secrets)
			if err != nil {
				return AdoptResult{}, err
			}
			s.Local.Seeds[seed.Dst] = hash
			if err := s.Local.Save(s.LocalPath); err != nil {
				return AdoptResult{}, err
			}
			msg := fmt.Sprintf("%s: template %s updated from %s", c.ID, sd.Src, sh.Tilde(s.Home, seed.Dst))
			result := AdoptResult{Path: sh.Tilde(s.Home, seed.Dst), Component: c.ID, Kind: "seed", Message: msg}
			if len(unmatched) > 0 {
				result.Warning = fmt.Sprintf("%s not found in the file, its placeholder is gone", strings.Join(unmatched, ", "))
				msg += " (warning: " + result.Warning + ")"
			}
			result.Message = msg
			return result, nil
		}
		for _, l := range c.Links {
			link := action.NewLink(env, l)
			if link.Dst != abs {
				continue
			}
			p, err := link.Probe()
			if err != nil {
				return AdoptResult{}, err
			}
			switch p.Status {
			case action.OK:
				return AdoptResult{Path: sh.Tilde(s.Home, link.Dst), Component: c.ID, Kind: "link", Message: fmt.Sprintf("%s: %s is already linked; edits are tracked in %s", c.ID, sh.Tilde(s.Home, link.Dst), l.Src)}, nil
			case action.Differs:
				if _, err := link.Apply(env, action.AdoptLive); err != nil {
					return AdoptResult{}, err
				}
				return AdoptResult{Path: sh.Tilde(s.Home, link.Dst), Component: c.ID, Kind: "link", Message: fmt.Sprintf("%s: %s copied into %s and linked", c.ID, sh.Tilde(s.Home, link.Dst), l.Src)}, nil
			default:
				return AdoptResult{}, fmt.Errorf("%s: %s is %s (%s); only a real file can be adopted", c.ID, sh.Tilde(s.Home, link.Dst), p.Status, p.Detail)
			}
		}
	}
	return AdoptResult{}, fmt.Errorf("%s is not a seed or link of any component: add it to %s first", path, manifest.FileName)
}

// StartAskpass routes sudo prompts of children to ask (see internal/askpass). It is a no-op
// as root or without /usr/bin/sudo. The returned stop forgets the password.
func (s *Session) StartAskpass(ask askpass.Ask) (stop func(), err error) {
	if os.Geteuid() == 0 {
		return func() {}, nil
	}
	if _, err := os.Stat("/usr/bin/sudo"); err != nil {
		return func() {}, nil //nolint:nilerr // no sudo on this machine
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("askpass: %w", err)
	}
	srv, err := askpass.Start(exe, ask, askpass.SudoValidate)
	if err != nil {
		return nil, err
	}
	s.Exec.AddEnv(srv.Env(s.Exec.Path())...)
	return srv.Close, nil
}
