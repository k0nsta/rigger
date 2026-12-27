package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/k0nsta/rigger/internal/app"
)

// adopt takes live files back into the setup repo.
func (c *cli) adopt(ctx context.Context, args []string) error {
	fs := newFlagSet("adopt", c.err)
	repoDir := fs.String("repo", "", "setup repo dir")
	host := fs.String("host", "", "host name")
	var paths []string
	for len(args) > 0 {
		p, rest := splitPositional(args)
		if p == "" {
			break
		}
		paths = append(paths, p)
		args = rest
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("usage: rigger adopt <path> [<path>…]  (a seeded or linked file, e.g. ~/.codex/config.toml)")
	}
	s, err := app.Open(app.Options{Repo: *repoDir, Host: *host, Home: c.home})
	if err != nil {
		return err
	}
	c.rememberSecrets(s)
	lock, err := app.AcquireLock(ctx, s.Home, s.Repo)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	c.noteElsewhere(s)
	adopted := make([]app.AdoptResult, 0, len(paths))
	for _, p := range paths {
		result, err := s.Adopt(ctx, p)
		if err != nil {
			return err
		}
		adopted = append(adopted, result)
		if !c.jsonMode {
			fmt.Fprintln(c.out, result.Message)
		}
	}
	if c.jsonMode {
		c.jsonData = map[string]any{"adopted": adopted, "share_with": "rigger sync"}
	} else {
		fmt.Fprintln(c.out, "share it with: rigger sync")
	}
	return nil
}
