// S-418 — the chat tool-call log is reduced on write.
//
// An agent's chat reply carries a log of the tools it called
// (payload.tool_calls, with a subagent's thread inside an entry), and a
// task subagent publishes its thread as a snapshot. Both are stored and
// shown to anyone who can read the conversation or the task. The runtime
// already reduces them; the control plane applies the same rules again on
// write, as defence in depth and for runtimes older than S-418, which sent
// the raw arguments:
//
//   - tool arguments keep only the ADR-0024 call-event fields of that
//     tool (toolEventBuilder.callFields): exec gives argv0, cmd_bytes and
//     exit details, read/write/edit a workspace path and byte count, and
//     a tool without an allowlist keeps nothing;
//   - free text (results, thread content) has the credential shapes the
//     tool-event normaliser knows replaced with [REDACTED];
//   - tool names that are not plain names become "?".
//
// Keys outside these rules are dropped from log entries and thread
// entries. Stored rows written before S-418 are not changed here.
package httpapi

import (
	"bytes"
	"encoding/json"
)

const chatToolLogKey = "tool_calls"

// chatToolArguments reduces one tool call's arguments to the ADR-0024
// call-event fields of the tool.
func chatToolArguments(tool string, raw json.RawMessage) map[string]any {
	b := &toolEventBuilder{fieldsOut: map[string]any{}}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return b.fieldsOut
	}
	if err := json.Unmarshal(trimmed, &b.fieldsIn); err != nil {
		return b.fieldsOut
	}
	// The 2 KiB rule of the event normaliser: an oversized argument set
	// keeps its numbers and booleans only.
	if len(trimmed) > toolEventMaxRawBytes {
		blankStrings(nil, b.fieldsIn)
	}
	b.callFields(tool)
	return b.fieldsOut
}

// chatToolText redacts the credential shapes in free text.
func chatToolText(s string) string {
	for _, rx := range toolEventSecretREs {
		s = rx.ReplaceAllString(s, toolEventRedacted)
	}
	return s
}

// chatToolName keeps a plain tool name; anything else becomes "?".
func chatToolName(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return toolEventPlaceholder
	}
	return normaliseToolName(s)
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func decodeArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	var a []json.RawMessage
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, false
	}
	return a, true
}

// copyBool and copyText copy a field of the right type, redacting text.
func copyBool(dst map[string]any, src map[string]json.RawMessage, key string) {
	var v bool
	if raw, ok := src[key]; ok && json.Unmarshal(raw, &v) == nil {
		dst[key] = v
	}
}

func copyText(dst map[string]any, src map[string]json.RawMessage, key string) {
	var v string
	if raw, ok := src[key]; ok && json.Unmarshal(raw, &v) == nil {
		dst[key] = chatToolText(v)
	}
}

// chatToolCallsList reduces a list of {name, arguments} entries (the
// assistant turns of a subagent thread).
func chatToolCallsList(raw json.RawMessage) []map[string]any {
	items, _ := decodeArray(raw)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		entry, ok := decodeObject(item)
		if !ok {
			continue
		}
		name := chatToolName(entry["name"])
		out = append(out, map[string]any{"name": name, "arguments": chatToolArguments(name, entry["arguments"])})
	}
	return out
}

// chatThreadEntry reduces one subagent thread entry.
func chatThreadEntry(raw json.RawMessage) (map[string]any, bool) {
	entry, ok := decodeObject(raw)
	if !ok {
		return nil, false
	}
	out := map[string]any{}
	var role string
	if json.Unmarshal(entry["role"], &role) == nil {
		out["role"] = role
	}
	copyText(out, entry, "content")
	if _, has := entry["name"]; has {
		out["name"] = chatToolName(entry["name"])
	}
	copyBool(out, entry, "ok")
	if calls, has := entry[chatToolLogKey]; has {
		out[chatToolLogKey] = chatToolCallsList(calls)
	}
	return out, true
}

// chatSubagentThread reduces a subagent's {thread, turns, steps}; other
// keys of the object are kept as they are only when keepOther is set
// (the task snapshot carries its own bookkeeping).
func chatSubagentThread(raw json.RawMessage, keepOther bool) (map[string]any, bool) {
	sub, ok := decodeObject(raw)
	if !ok {
		return nil, false
	}
	out := map[string]any{}
	if keepOther {
		for k, v := range sub {
			out[k] = v
		}
	}
	items, _ := decodeArray(sub["thread"])
	thread := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if entry, ok := chatThreadEntry(item); ok {
			thread = append(thread, entry)
		}
	}
	out["thread"] = thread
	var turns float64
	if json.Unmarshal(sub["turns"], &turns) == nil {
		out["turns"] = turns
	}
	if steps, ok := decodeArray(sub["steps"]); ok {
		names := make([]string, 0, len(steps))
		for _, s := range steps {
			names = append(names, chatToolName(s))
		}
		out["steps"] = names
	}
	return out, true
}

// chatToolLogEntry reduces one entry of payload.tool_calls.
func chatToolLogEntry(raw json.RawMessage) (map[string]any, bool) {
	entry, ok := decodeObject(raw)
	if !ok {
		return nil, false
	}
	name := chatToolName(entry["name"])
	out := map[string]any{"name": name, "arguments": chatToolArguments(name, entry["arguments"])}
	copyBool(out, entry, "ok")
	copyText(out, entry, "result")
	if rawSub, has := entry["subagent"]; has {
		if sub, ok := chatSubagentThread(rawSub, false); ok {
			out["subagent"] = sub
		}
	}
	return out, true
}

// sanitizeChatToolLog applies the S-418 rules to a message payload's
// tool_calls log. A payload without one is returned unchanged.
func sanitizeChatToolLog(payload json.RawMessage) json.RawMessage {
	if !bytes.Contains(payload, []byte(`"`+chatToolLogKey+`"`)) {
		return payload
	}
	top, ok := decodeObject(payload)
	if !ok {
		return payload
	}
	raw, has := top[chatToolLogKey]
	if !has {
		return payload
	}
	items, _ := decodeArray(raw)
	log := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if entry, ok := chatToolLogEntry(item); ok {
			log = append(log, entry)
		}
	}
	encoded, err := json.Marshal(log)
	if err != nil {
		encoded = json.RawMessage(`[]`)
	}
	top[chatToolLogKey] = encoded
	out, err := json.Marshal(top)
	if err != nil {
		return payload
	}
	return out
}

// sanitizeSubagentSnapshot applies the S-418 rules to a task subagent's
// published thread snapshot; its other keys stay as they are.
func sanitizeSubagentSnapshot(snapshot []byte) []byte {
	sub, ok := chatSubagentThread(snapshot, true)
	if !ok {
		return snapshot
	}
	out, err := json.Marshal(sub)
	if err != nil {
		return snapshot
	}
	return out
}
