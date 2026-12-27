package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/k0nsta/rigger/internal/jsonkeys"
	"github.com/k0nsta/rigger/internal/sh"
	"github.com/k0nsta/rigger/internal/state"
)

const attributesStart = "# rigger overrides begin"
const attributesEnd = "# rigger overrides end"

func (c *cli) filter(args []string) error {
	if len(args) < 3 || (args[0] != "clean" && args[0] != "smudge") {
		return errors.New("usage: rigger filter clean|smudge --host <host> <path>")
	}
	fs := newFlagSet("filter", c.err)
	host := fs.String("host", "", "host name")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *host == "" || fs.NArg() != 1 {
		return errors.New("usage: rigger filter clean|smudge --host <host> <path>")
	}
	path := filepath.ToSlash(filepath.Clean(fs.Arg(0)))
	if filepath.IsAbs(fs.Arg(0)) || path == ".." || strings.HasPrefix(path, "../") {
		return fmt.Errorf("invalid filter path %q", fs.Arg(0))
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return fmt.Errorf("find git repository: %w", err)
	}
	repo := strings.TrimSpace(string(root))
	hf, err := state.LoadHost(state.HostPath(repo, *host))
	if err != nil {
		return err
	}
	if hf == nil {
		hf = &state.HostFile{}
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	var output []byte
	if args[0] == "smudge" {
		output = filterSmudge(input, hf.Overrides[path])
	} else {
		head, e := exec.Command("git", "-C", repo, "show", "HEAD:"+path).Output()
		if e != nil {
			output = input
		} else {
			output = filterClean(input, head, hf.Overrides[path])
		}
	}
	_, err = os.Stdout.Write(output)
	return err
}

func filterClean(input, head []byte, owned map[string]any) []byte {
	if len(owned) == 0 || !json.Valid(input) || !json.Valid(head) {
		return input
	}
	out := append([]byte(nil), input...)
	keys := sortedOverrideKeys(owned)
	for _, key := range keys {
		v, found, err := jsonkeys.Get(head, key)
		if err != nil {
			return input
		}
		if found {
			out, err = jsonkeys.Set(out, key, json.RawMessage(v))
		} else {
			out, err = jsonkeys.Delete(out, key)
		}
		if err != nil {
			return input
		}
	}
	return out
}

func filterSmudge(input []byte, owned map[string]any) []byte {
	if len(owned) == 0 || !json.Valid(input) {
		return input
	}
	out := append([]byte(nil), input...)
	for _, key := range sortedOverrideKeys(owned) {
		var err error
		out, err = jsonkeys.Set(out, key, owned[key])
		if err != nil {
			return input
		}
	}
	return out
}

func sortedOverrideKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// registerFilter repairs this checkout's filter config and private attributes on every apply/sync.
func registerFilter(ctx context.Context, sRepo, host, binary string, overrides map[string]map[string]any, runner *sh.Exec) error {
	if _, err := os.Stat(filepath.Join(sRepo, ".git")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, mode := range []string{"clean", "smudge"} {
		cmd := fmt.Sprintf("%s filter %s --host %s %%f", shellQuote(binary), mode, shellQuote(host))
		res, err := runner.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", sRepo, "config", "filter.rigger." + mode, cmd}})
		if err != nil {
			return err
		}
		if res.Code != 0 {
			return fmt.Errorf("git config filter.rigger.%s: %s", mode, strings.TrimSpace(res.Output))
		}
	}
	res, err := runner.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", sRepo, "config", "filter.rigger.required", "false"}})
	if err != nil {
		return err
	}
	if res.Code != 0 {
		return fmt.Errorf("git config filter.rigger.required: %s", strings.TrimSpace(res.Output))
	}
	var lines []string
	for path := range overrides {
		lines = append(lines, filepath.ToSlash(path)+" filter=rigger")
	}
	sort.Strings(lines)
	res, err = runner.Run(ctx, sh.Cmd{Path: "git", Args: []string{"-C", sRepo, "rev-parse", "--git-path", "info/attributes"}})
	if err != nil {
		return err
	}
	if res.Code != 0 {
		return fmt.Errorf("git rev-parse --git-path info/attributes: %s", strings.TrimSpace(res.Output))
	}
	attrPath := strings.TrimSpace(res.Output)
	if !filepath.IsAbs(attrPath) {
		attrPath = filepath.Join(sRepo, attrPath)
	}
	if err := os.MkdirAll(filepath.Dir(attrPath), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(attrPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text := string(data)
	marked := false
	if i := strings.Index(text, attributesStart); i >= 0 {
		if j := strings.Index(text[i:], attributesEnd); j >= 0 {
			marked = true
			end := i + j + len(attributesEnd)
			text = strings.TrimRight(text[:i], "\n") + text[end:]
		}
	}
	if len(lines) > 0 {
		block := attributesStart + "\n" + strings.Join(lines, "\n") + "\n" + attributesEnd + "\n"
		text = strings.TrimRight(text, "\n")
		if text != "" {
			text += "\n"
		}
		text += block
	}
	if text == "" && !marked {
		return nil
	}
	return os.WriteFile(attrPath, []byte(text), 0o644)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
