package main

import (
	"os"
	"testing"

	"github.com/k0nsta/rigger/internal/testutil"
)

func TestMain(m *testing.M) {
	if os.Getenv("RIGGER_TEST_FILTER") == "1" {
		c := &cli{out: os.Stdout, err: os.Stderr, in: os.Stdin}
		args := os.Args[1:]
		if len(args) > 0 && args[0] == "filter" {
			args = args[1:]
		}
		if err := c.filter(args); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	if err := os.Setenv("RIGGER_TEST_FILTER", "1"); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(testutil.RunWithOwnGitConfig(m))
}
