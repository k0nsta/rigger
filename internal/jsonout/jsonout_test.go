package jsonout

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScrubCoversNestedStringsAndSplitToken(t *testing.T) {
	record := Record{Command: "sync", State: Done, Data: map[string]any{
		"summary": "token ghp_" + "abcdefghijklmnopqrstuvwxyz123456",
		"steps":   []string{"https://user:password@example.test/repo"},
		"person":  []any{map[string]any{"error": "sk-abcdefghijklmnopqrstuvwxyz123456"}},
	}}
	b, err := json.Marshal(record)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "ghp_")
	assert.NotContains(t, string(b), "sk-")
	assert.NotContains(t, string(b), "password")
	assert.Contains(t, string(b), "[REDACTED]")
}

func TestScrubKnownSecretFromRecordFields(t *testing.T) {
	record := Record{Version: 1, Command: "apply", State: Error, Secrets: []string{"tok-123456"},
		Error: &ErrorRecord{Kind: "other", Message: "command failed with tok-123456"},
		Data: map[string]any{"summary": "ran tok-123456", "steps": []string{"run tok-123456"},
			"person": []any{map[string]any{"error": "failed tok-123456"}}}}
	b, err := json.Marshal(record)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "tok-123456")
	assert.Contains(t, string(b), "[REDACTED]")
}

func TestExitCodes(t *testing.T) {
	assert.Equal(t, 0, ExitCode(Done))
	assert.Equal(t, 1, ExitCode(Error))
	assert.Equal(t, 3, ExitCode(NeedsAnswers))
	assert.Equal(t, 4, ExitCode(NeedsPerson))
}
