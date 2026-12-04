package domain

// S-330: done-condition evaluation and wait-spec validation tests.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMatchJSONDotPath(t *testing.T) {
	dw := &DoneWhen{JSONField: "job.state", Equals: "success"}
	body := []byte(`{"job":{"state":"success"},"n":1}`)
	matched, snippet := MatchJSON(dw, body)
	require.True(t, matched)
	require.Contains(t, snippet, "success")

	dw2 := &DoneWhen{JSONField: "job.state", Equals: "success"}
	body2 := []byte(`{"job":{"state":"running"}}`)
	matched, _ = MatchJSON(dw2, body2)
	require.False(t, matched)

	// Missing path is a non-match, not an error.
	dw3 := &DoneWhen{JSONField: "nope.deep", Equals: "x"}
	matched, _ = MatchJSON(dw3, body)
	require.False(t, matched)
}

func TestMatchJSONScalarForms(t *testing.T) {
	body := []byte(`{"ok":true,"count":42,"ratio":1.5,"nilv":null}`)
	cases := []struct {
		field, equals string
		want          bool
	}{
		{"ok", "true", true},
		{"ok", "false", false},
		{"count", "42", true},
		{"ratio", "1.5", true},
		{"nilv", "null", true},
	}
	for _, tc := range cases {
		matched, _ := MatchJSON(&DoneWhen{JSONField: tc.field, Equals: tc.equals}, body)
		require.Equal(t, tc.want, matched, tc.field+"="+tc.equals)
	}
}

func TestMatchContains(t *testing.T) {
	dw := &DoneWhen{Contains: "BUILD SUCCESS"}
	matched, snippet := MatchContains(dw, []byte("log\nBUILD SUCCESS in 3s"))
	require.True(t, matched)
	require.Contains(t, snippet, "BUILD SUCCESS")
	matched, _ = MatchContains(dw, []byte("log\nBUILD FAILURE"))
	require.False(t, matched)
}

func TestValidateDoneWhen(t *testing.T) {
	ok := json.RawMessage(`{"json_field":"status","equals":"success"}`)
	dw, err := ValidateDoneWhen(ok)
	require.NoError(t, err)
	require.Equal(t, "status", dw.JSONField)

	_, err = ValidateDoneWhen(json.RawMessage(`{}`))
	require.Error(t, err)

	_, err = ValidateDoneWhen(json.RawMessage(`{"json_field":"status"}`))
	require.Error(t, err)

	_, err = ValidateDoneWhen(json.RawMessage(`{"contains":"done","status_code":500}`))
	require.Error(t, err)
}

func TestValidateWaitURL(t *testing.T) {
	_, err := ValidateWaitURL("http://example.com/x")
	require.Error(t, err)
	_, err = ValidateWaitURL("https://example.com/x")
	require.NoError(t, err)
}

func TestValidateWaitBounds(t *testing.T) {
	require.Error(t, ValidateWaitInterval(MinWaitIntervalSeconds-1))
	require.NoError(t, ValidateWaitInterval(MinWaitIntervalSeconds))
	require.Error(t, ValidateWaitInterval(MaxWaitIntervalSeconds+1))

	now := time.Now().UTC()
	require.Error(t, ValidateWaitDeadline(now.Add(-time.Second), now))
	require.NoError(t, ValidateWaitDeadline(now.Add(time.Hour), now))
	require.Error(t, ValidateWaitDeadline(now.Add(31*24*time.Hour), now))
}
