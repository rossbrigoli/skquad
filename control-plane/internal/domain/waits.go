package domain

// S-330: built-in WAIT_FOR — "wake me when an external condition is
// true" without burning tokens while waiting.
//
// A Wait is the durable record of one outbound condition check: the
// control plane fetches a URL on an interval (plain code, no LLM) and
// wakes the creating agent exactly once — when the condition matches
// or when the deadline expires. It complements S-281 cron: cron is
// "wake me at a time", wait_for is "wake me when a fact changes".
// Short waits (minutes) stay agent-side by design (Ross, 2026-12-02):
// the interval floor and deadline floor below enforce that the
// platform is never used as a short-poll loop.
//
// The check is deliberately generic — URL + done-condition — so the
// platform holds no CI-, build- or vendor-specific concept. "GitHub
// checks are green" is just one wait spec among many.

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	// MinWaitIntervalSeconds is the floor between checks of one wait
	// (10 min). Ross's policy: minutes-scale waits belong to the agent
	// itself (stay busy, or cron 'wake me in N'); the platform takes
	// over only for longer external processes.
	MinWaitIntervalSeconds = 600
	// MaxWaitIntervalSeconds keeps a "check yearly" honest (use a cron
	// 'at' job for anything sparser).
	MaxWaitIntervalSeconds = 7 * 24 * 60 * 60 // 7 days
	// MaxWaitDeadlineSeconds bounds a wait's whole lifetime (30 days).
	MaxWaitDeadlineSeconds = 30 * 24 * 60 * 60
	// MaxWaitTitle caps the optional human label.
	MaxWaitTitle = 200
	// MaxWaitURL caps the target URL length.
	MaxWaitURL = 2048
	// MaxWaitBearer caps an optional bearer token.
	MaxWaitBearer = 4096
	// MaxDoneWhenSpec caps the serialized done-condition spec.
	MaxDoneWhenSpec = 2048
)

// Wait status values recorded in last_check_status / surfaced to agents.
const (
	WaitStatusPending = "pending"
	WaitStatusMatched = "matched"
	WaitStatusExpired = "expired"
	WaitStatusFailed  = "failed"
)

// Wait is one durable external-condition watch owned by an agent.
type Wait struct {
	ID      string `json:"id"`
	AgentID string `json:"agent_id"`
	SquadID string `json:"squad_id"`
	// Title labels the wait in listings and in the fired task.
	Title string `json:"title,omitempty"`
	// URL is the absolute https URL fetched on each check.
	URL string `json:"url"`
	// Bearer is an optional bearer token sent on the request (for
	// private APIs, e.g. GitHub check-runs). Stored server-side like a
	// cron message is; never echoed back in listings.
	Bearer string `json:"-"`
	// TaskID optionally links the wait to a task the agent is working
	// on; the outcome is also posted to that task's thread.
	TaskID string `json:"task_id,omitempty"`
	// IntervalSeconds between checks (>= MinWaitIntervalSeconds).
	IntervalSeconds int `json:"interval_seconds"`
	// Deadline is the hard stop: the wait fires as expired at the
	// first check at/after this instant without a match.
	Deadline time.Time `json:"deadline"`
	// DoneWhen is the match condition (see DoneWhen validation).
	DoneWhen json.RawMessage `json:"done_when"`

	Enabled         bool      `json:"enabled"`
	NextCheckAt     time.Time `json:"next_check_at"`
	LastCheckAt     time.Time `json:"last_check_at,omitempty"`
	LastCheckStatus string    `json:"last_check_status,omitempty"`
	FailCount       int       `json:"fail_count"`
	DisabledReason  string    `json:"disabled_reason,omitempty"`
	// ResultSnippet is a short excerpt of the matching (or final)
	// response, delivered to the agent when the wait fires.
	ResultSnippet string    `json:"result_snippet,omitempty"`
	CreatedByType string    `json:"created_by_type"`
	CreatedByID   string    `json:"created_by_id"`
	CreatedAt     time.Time `json:"created_at"`
}

// DoneWhen is the wire shape of the done-condition. At least one of
// (JSONField+Equals) or Contains must be set.
type DoneWhen struct {
	// JSONField is a dot path into the JSON response (e.g.
	// "status" or "job.state"). Requires Equals.
	JSONField string `json:"json_field,omitempty"`
	// Equals compares the JSON value (strings directly, other scalars
	// by their JSON text, bools "true"/"false", numbers via JSON text).
	Equals string `json:"equals,omitempty"`
	// Contains matches a substring of the raw response body.
	Contains string `json:"contains,omitempty"`
	// StatusCode optionally pins the expected HTTP status (default:
	// any 2xx).
	StatusCode int `json:"status_code,omitempty"`
}

// ValidateDoneWhen normalizes and checks the condition spec.
func ValidateDoneWhen(raw json.RawMessage) (*DoneWhen, error) {
	if len(raw) == 0 || len(raw) > MaxDoneWhenSpec {
		return nil, fmt.Errorf("done_when is required and must be <= %d bytes", MaxDoneWhenSpec)
	}
	var dw DoneWhen
	if err := json.Unmarshal(raw, &dw); err != nil {
		return nil, fmt.Errorf("done_when must be a JSON object: %v", err)
	}
	dw.JSONField = strings.TrimSpace(dw.JSONField)
	dw.Contains = strings.TrimSpace(dw.Contains)
	dw.Equals = strings.TrimSpace(dw.Equals)
	if dw.JSONField == "" && dw.Contains == "" {
		return nil, fmt.Errorf("done_when needs json_field+equals or contains")
	}
	if dw.JSONField != "" && dw.Equals == "" {
		return nil, fmt.Errorf("done_when.json_field requires done_when.equals")
	}
	if dw.JSONField == "" && dw.Equals != "" && dw.Contains == "" {
		return nil, fmt.Errorf("done_when.equals requires done_when.json_field")
	}
	if dw.StatusCode != 0 && (dw.StatusCode < 100 || dw.StatusCode > 599) {
		return nil, fmt.Errorf("done_when.status_code must be a valid HTTP status")
	}
	if dw.StatusCode >= 400 {
		return nil, fmt.Errorf("done_when.status_code >= 400 is not a done condition")
	}
	return &dw, nil
}

// ValidateWaitURL enforces the URL shape accepted at creation. The
// poller additionally guards the resolved address at fetch time.
func ValidateWaitURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", fmt.Errorf("url is required")
	}
	if len(u) > MaxWaitURL {
		return "", fmt.Errorf("url exceeds %d characters", MaxWaitURL)
	}
	if !strings.HasPrefix(u, "https://") {
		return "", fmt.Errorf("url must be an absolute https:// URL")
	}
	return u, nil
}

// ValidateWaitInterval bounds the check interval.
func ValidateWaitInterval(seconds int) error {
	if seconds < MinWaitIntervalSeconds || seconds > MaxWaitIntervalSeconds {
		return fmt.Errorf("interval_seconds %d out of range [%d, %d] (10 minutes to 7 days)",
			seconds, MinWaitIntervalSeconds, MaxWaitIntervalSeconds)
	}
	return nil
}

// ValidateWaitDeadline bounds the wait's lifetime.
func ValidateWaitDeadline(deadline time.Time, now time.Time) error {
	if deadline.IsZero() {
		return fmt.Errorf("deadline is required")
	}
	remaining := deadline.Sub(now)
	if remaining <= 0 {
		return fmt.Errorf("deadline must be in the future")
	}
	if remaining > time.Duration(MaxWaitDeadlineSeconds)*time.Second {
		return fmt.Errorf("deadline must be within %d days of creation", MaxWaitDeadlineSeconds/86400)
	}
	return nil
}

// MatchJSON evaluates the done-condition's JSON clause against a
// decoded response body. Returns (matched, excerpt).
func MatchJSON(dw *DoneWhen, body []byte) (bool, string) {
	if dw.JSONField == "" {
		return false, ""
	}
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return false, ""
	}
	value, ok := lookupJSONPath(doc, dw.JSONField)
	if !ok {
		return false, ""
	}
	text := jsonScalarText(value)
	if text == dw.Equals {
		return true, snippetAround(string(body), dw.Equals)
	}
	return false, ""
}

// MatchContains evaluates the raw-substring clause.
func MatchContains(dw *DoneWhen, body []byte) (bool, string) {
	if dw.Contains == "" {
		return false, ""
	}
	if idx := strings.Index(string(body), dw.Contains); idx >= 0 {
		return true, snippetAround(string(body), dw.Contains)
	}
	return false, ""
}

// lookupJSONPath walks a dot path of object keys. Array indexing is
// deliberately unsupported in v1 (keeps the spec trivially
// declarable); objects inside arrays are reachable only via keys.
func lookupJSONPath(doc any, path string) (any, bool) {
	current := doc
	for _, key := range strings.Split(path, ".") {
		obj, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = obj[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

// jsonScalarText renders a JSON value for comparison: strings as-is,
// everything else by its compact JSON text.
func jsonScalarText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	case nil:
		return "null"
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(b)
	}
}

// MaxResultSnippetBytes caps what of the response is delivered to the
// agent when a wait fires.
const MaxResultSnippetBytes = 512

func snippetAround(body, needle string) string {
	body = strings.TrimSpace(string(body))
	if len(body) <= MaxResultSnippetBytes {
		return body
	}
	idx := strings.Index(body, needle)
	if idx < 0 {
		return body[:MaxResultSnippetBytes]
	}
	start := idx - MaxResultSnippetBytes/2
	if start < 0 {
		start = 0
	}
	end := start + MaxResultSnippetBytes
	if end > len(body) {
		end = len(body)
	}
	return body[start:end]
}
