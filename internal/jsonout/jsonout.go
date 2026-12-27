// Package jsonout defines rigger's versioned machine-readable command result.
package jsonout

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const Version = 1

const (
	Done         = "done"
	NeedsAnswers = "needs_answers"
	NeedsPerson  = "needs_person"
	Error        = "error"
)

const (
	ExitDone         = 0
	ExitError        = 1
	ExitNeedsAnswers = 3
	ExitNeedsPerson  = 4
)

const (
	KindConflict         = "conflict"
	KindUncommitted      = "uncommitted"
	KindRebaseInProgress = "rebase_in_progress"
	KindNoAnswer         = "no_answer"
	KindLeak             = "leak"
	KindOffDefaultBranch = "off_default_branch"
	KindNoHost           = "no_host"
	KindNoProfile        = "no_profile"
	KindInvalidAnswers   = "invalid_answers"
	KindInvalidOverrides = "invalid_overrides"
	KindBusy             = "busy"
	KindUsage            = "usage"
	KindOther            = "other"
)

// Record is the common envelope. Command-specific fields live in Data.
type Record struct {
	Version int            `json:"v"`
	Command string         `json:"command"`
	State   string         `json:"state"`
	Log     string         `json:"log,omitempty"`
	Error   *ErrorRecord   `json:"error,omitempty"`
	Data    map[string]any `json:"-"`
	Secrets []string       `json:"-"`
}

type ErrorRecord struct {
	Kind    string   `json:"kind"`
	Message string   `json:"message"`
	Files   []string `json:"files,omitempty"`
	Fix     []string `json:"fix,omitempty"`
	File    string   `json:"file,omitempty"`
	Rule    string   `json:"rule,omitempty"`
}

func (r Record) MarshalJSON() ([]byte, error) {
	m := map[string]any{"v": r.Version, "command": r.Command, "state": r.State}
	if r.Log != "" {
		m["log"] = r.Log
	}
	if r.Error != nil {
		m["error"] = r.Error
	}
	for k, v := range r.Data {
		m[k] = v
	}
	return json.Marshal(scrubValueWithSecrets(m, r.Secrets))
}

var (
	credentials = regexp.MustCompile(`(?i)(gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_-]{20,}|xox[abp]-[A-Za-z0-9-]{10,})`)
	userinfo    = regexp.MustCompile(`(https?://)[^/@\s]+@`)
)

// Scrub removes common credential forms and URL userinfo from every string in a record.
func Scrub(s string) string {
	s = credentials.ReplaceAllString(s, "[REDACTED]")
	s = userinfo.ReplaceAllString(s, `${1}`)
	return s
}

func scrubValueWithSecrets(v any, secrets []string) any {
	v = scrubValue(v)
	for _, secret := range secrets {
		if secret != "" && !strings.HasPrefix(secret, "op://") {
			v = replaceStringValue(v, secret)
		}
	}
	return v
}

func replaceStringValue(v any, secret string) any {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, secret, "[REDACTED]")
	case []any:
		for i := range x {
			x[i] = replaceStringValue(x[i], secret)
		}
		return x
	case []string:
		for i := range x {
			x[i] = strings.ReplaceAll(x[i], secret, "[REDACTED]")
		}
		return x
	case map[string]any:
		for k, value := range x {
			x[k] = replaceStringValue(value, secret)
		}
		return x
	default:
		return v
	}
}

func scrubValue(v any) any {
	switch x := v.(type) {
	case string:
		return Scrub(x)
	case []string:
		out := make([]string, len(x))
		for i := range x {
			out[i] = Scrub(x[i])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = scrubValue(x[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[Scrub(k)] = scrubValue(v)
		}
		return out
	case nil, bool, float64, float32, int, int64, uint, uint64:
		return x
	default:
		// ErrorRecord and other typed structs marshal to JSON first, then scrub as generic data.
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		var decoded any
		if json.Unmarshal(b, &decoded) != nil {
			return fmt.Sprint(v)
		}
		return scrubValue(decoded)
	}
}

// ExitCode maps record states to the stable process contract.
func ExitCode(state string) int {
	switch state {
	case Done:
		return ExitDone
	case NeedsAnswers:
		return ExitNeedsAnswers
	case NeedsPerson:
		return ExitNeedsPerson
	default:
		return ExitError
	}
}

func (r Record) String() string { b, _ := json.Marshal(r); return strings.TrimSpace(string(b)) }

// StripURLUserinfo is retained as a helper for callers constructing human summaries.
func StripURLUserinfo(s string) string {
	return userinfo.ReplaceAllStringFunc(s, func(raw string) string {
		u, err := url.Parse(strings.TrimSuffix(raw, "@"))
		if err != nil {
			return ""
		}
		return u.Scheme + "://"
	})
}
