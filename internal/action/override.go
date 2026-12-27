package action

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/k0nsta/rigger/internal/jsonkeys"
	"github.com/k0nsta/rigger/internal/sh"
)

// Override supplies host-specific defaults for keys absent from a linked JSON file.
type Override struct {
	Repo   string
	Path   string // repo-relative, slash-separated path
	Src    string // absolute repo path
	Dst    string // absolute live path
	Values map[string]any
}

// OverrideProbe is the result of checking which configured keys are absent.
type OverrideProbe struct {
	Status Status
	Keys   []string
}

// Probe reports missing configured keys. Existing values, including values different from
// the host default, are left alone.
func (o Override) Probe() (OverrideProbe, error) {
	data, err := os.ReadFile(o.Src)
	if err != nil {
		return OverrideProbe{}, fmt.Errorf("read %s: %w", o.Src, err)
	}
	p := OverrideProbe{Status: OK}
	for key := range o.Values {
		_, found, err := jsonkeys.Get(data, key)
		if err != nil {
			return OverrideProbe{}, fmt.Errorf("%s key %q: %w", o.Path, key, err)
		}
		if !found {
			p.Keys = append(p.Keys, key)
		}
	}
	if len(p.Keys) > 0 {
		p.Status = Missing
	}
	return p, nil
}

// Apply fills absent keys in a live symlink (or one linked earlier in this apply), then
// restats the repo path if its clean contents still match HEAD.
func (o Override) Apply(ctx context.Context, runner Runner, p OverrideProbe) error {
	if len(p.Keys) == 0 {
		return nil
	}
	target, err := filepath.EvalSymlinks(o.Dst)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("resolve live file %s: %w", o.Dst, err)
	}
	source, err := filepath.EvalSymlinks(o.Src)
	if err != nil {
		return fmt.Errorf("resolve source file %s: %w", o.Src, err)
	}
	if filepath.Clean(target) != filepath.Clean(source) {
		return nil
	}
	data, err := os.ReadFile(o.Src)
	if err != nil {
		return fmt.Errorf("read %s: %w", o.Src, err)
	}
	changed := false
	for _, key := range p.Keys {
		_, found, err := jsonkeys.Get(data, key)
		if err != nil {
			return fmt.Errorf("%s key %q: %w", o.Path, key, err)
		}
		if found {
			continue
		}
		data, err = jsonkeys.Set(data, key, o.Values[key])
		if err != nil {
			return fmt.Errorf("%s key %q: %w", o.Path, key, err)
		}
		changed = true
	}
	if !changed {
		return nil
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(o.Src); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.WriteFile(o.Src, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", o.Src, err)
	}
	return restatOwned(ctx, runner, o.Repo, o.Path)
}

func restatOwned(ctx context.Context, runner Runner, repo, path string) error {
	clean, err := gitOutput(ctx, runner, repo, "hash-object", "--path", path, path)
	if err != nil {
		return err
	}
	head, err := gitOutput(ctx, runner, repo, "rev-parse", "HEAD:"+path)
	if err != nil {
		return nil // a new file has no HEAD blob to restat against
	}
	if strings.TrimSpace(clean) != strings.TrimSpace(head) {
		return nil
	}
	_, err = gitOutput(ctx, runner, repo, "add", "--", path)
	return err
}

func gitOutput(ctx context.Context, runner Runner, repo string, args ...string) (string, error) {
	res, err := runner.Run(ctx, sh.Cmd{Path: "git", Args: append([]string{"-C", repo}, args...)})
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(res.Output))
	}
	return res.Output, nil
}
