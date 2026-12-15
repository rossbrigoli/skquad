package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	teCallID = "0123456789abcdef0123456789abcdef"
	// Credential-shaped test values (not real secrets).
	teGHToken = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	teAWSKey  = "AKIA" + "ABCDEFGHIJKLMNOP"
)

func mustNormalise(t *testing.T, raw string) *domain.ToolEvent {
	t.Helper()
	e, ok := normaliseToolEvent(json.RawMessage(raw))
	if !ok {
		t.Fatalf("event rejected as invalid: %s", raw)
	}
	return e
}

func eventFields(t *testing.T, e *domain.ToolEvent) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(e.Fields, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func callJSON(tool string, fields string) string {
	b, _ := json.Marshal(tool)
	return `{"seq":3,"kind":"call","tool":` + string(b) + `,"call_id":"` + teCallID + `","origin":"task","ok":true,"error_class":"","fields":` + fields + `}`
}

func TestNormaliseToolNames(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"exec":                        "exec",
		"board.claim":                 "board.claim",
		"":                            "?",
		"rm -rf":                      "?",
		strings.Repeat("a", 65):       "?",
		teGHToken:                     "?",
		"aws-" + teAWSKey:             "?",
		"ghp_abcdefgh.ijklmnopqrstuv": "?", // split by a dot
		strings.Repeat("ab12.", 8):    "?", // 32+ only with the dots removed
		// No digit: a long run of letters is a name, not a secret.
		strings.Repeat("abcd.", 8): strings.Repeat("abcd.", 8),
	}
	for in, want := range cases {
		if got := normaliseToolName(in); got != want {
			t.Errorf("normaliseToolName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormaliseToolPath(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"src/main.go":      "src/main.go",
		"./a/b/../c.txt":   "a/c.txt",
		"/etc/passwd":      toolEventOutsideWorkspace,
		"../../etc/shadow": toolEventOutsideWorkspace,
		"a/../../x":        toolEventOutsideWorkspace,
		"~/.ssh/id_rsa":    toolEventOutsideWorkspace,
		`C:\Windows`:       toolEventOutsideWorkspace,
		"a\x00b\x1bc.txt":  "a\uFFFDb\uFFFDc.txt",
		// A credential shape redacts its whole token run.
		"keys/" + teAWSKey: toolEventRedacted,
		"tok/" + teGHToken: toolEventRedacted,
		"agent-runtime/skquad_runtime/builtin_tools/very/deep/module.py": "agent-runtime/skquad_runtime/builtin_tools/very/deep/module.py",
		"cache/" + strings.Repeat("Zx9", 12) + ".bin":                    "cache/" + toolEventRedacted + ".bin",
	}
	for in, want := range cases {
		if got := normaliseToolPath(in); got != want {
			t.Errorf("normaliseToolPath(%q) = %q, want %q", in, got, want)
		}
	}
	long := normaliseToolPath(strings.Repeat("é/", 300))
	if len(long) > toolEventMaxPath || !strings.HasPrefix(long, "é/") {
		t.Fatalf("long path: %d bytes", len(long))
	}
}

func TestNormaliseURLHost(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"api.github.com":                         "api.github.com",
		"API.GitHub.com":                         "api.github.com",
		"example.com:8443":                       "example.com:8443",
		"10.0.0.1":                               "10.0.0.1",
		"[::1]:8080":                             "[::1]:8080",
		"":                                       "?",
		"user:pw@example.com":                    "?",
		"example.com/path":                       "?",
		"example.com?q=1":                        "?",
		"example.com:99999":                      "?",
		"example.com:":                           "?",
		"bad host.com":                           "?",
		strings.Repeat("a", 32) + ".example.com": "?",
		"ghp_abcdefgh.ijklmnopqrstuvwxyz.attacker.example":        "?",
		"akiaiosfodnn7example.examplecdn.com":                     "?",                                                       // caught by the dot-stripped run
		"aaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbb.cccc.attacker.example": "aaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbb.cccc.attacker.example", // no digit
		"aaaa1aaaaaaaaaaa.bbbbbbbbbbbbbbbb.cccc.attacker.example": "?",
	}
	for in, want := range cases {
		if got := normaliseURLHost(in); got != want {
			t.Errorf("normaliseURLHost(%q) = %q, want %q", in, got, want)
		}
	}
	// A credential shape is checked before lowercasing.
	if got := normaliseURLHost(teAWSKey + ".x.io"); got != "?" {
		t.Errorf("AKIA host = %q", got)
	}
}

func TestNormaliseToolEventCallFields(t *testing.T) {
	t.Parallel()
	e := mustNormalise(t, callJSON("exec", `{"argv0":"git","background":false,"cmd_bytes":38,"exit_code":0,"command":"git push","stdout":"x"}`))
	f := eventFields(t, e)
	if f["argv0"] != "git" || f["cmd_bytes"] != float64(38) || f["background"] != false || f["exit_code"] != float64(0) {
		t.Fatalf("exec fields: %v", f)
	}
	if _, ok := f["command"]; ok {
		t.Fatal("command text stored")
	}
	if _, ok := f["normalised"]; ok {
		t.Fatal("dropping unknown keys must not set normalised")
	}
	// ADR-0028 D4: the tier is kept; an unknown one becomes the placeholder.
	f = eventFields(t, mustNormalise(t, callJSON("exec", `{"argv0":"go","tier":"medium","denied":true}`)))
	if f["tier"] != "medium" || f["denied"] != true {
		t.Fatalf("exec tier: %v", f)
	}
	f = eventFields(t, mustNormalise(t, callJSON("exec", `{"tier":"root"}`)))
	if f["tier"] != toolEventPlaceholder || f["normalised"] != true {
		t.Fatalf("unknown exec tier: %v", f)
	}
	// ADR-0028 D3: the approval outcome likewise.
	f = eventFields(t, mustNormalise(t, callJSON("exec", `{"tier":"high","approval":"standing"}`)))
	if f["approval"] != "standing" {
		t.Fatalf("exec approval: %v", f)
	}
	f = eventFields(t, mustNormalise(t, callJSON("exec", `{"approval":"granted-by-me"}`)))
	if f["approval"] != toolEventPlaceholder || f["normalised"] != true {
		t.Fatalf("unknown exec approval: %v", f)
	}
	// A signal-killed process keeps its negative exit code.
	f = eventFields(t, mustNormalise(t, callJSON("exec", `{"exit_code":-9}`)))
	if f["exit_code"] != float64(-9) {
		t.Fatalf("exit_code: %v", f)
	}

	f = eventFields(t, mustNormalise(t, callJSON("write", `{"path":"/etc/passwd","bytes":-5}`)))
	if f["path"] != toolEventOutsideWorkspace || f["bytes"] != float64(0) || f["normalised"] != true {
		t.Fatalf("write fields: %v", f)
	}
	f = eventFields(t, mustNormalise(t, callJSON("browser", `{"action":"type","url_host":"example.com"}`)))
	if f["action"] != "type" || f["url_host"] != nil {
		t.Fatalf("browser type must not keep url_host: %v", f)
	}
	f = eventFields(t, mustNormalise(t, callJSON("browser", `{"action":"open","url_host":"example.com"}`)))
	if f["url_host"] != "example.com" {
		t.Fatalf("browser open: %v", f)
	}
	f = eventFields(t, mustNormalise(t, callJSON("process", `{"action":"explode","data_bytes":3}`)))
	if f["action"] != "?" || f["normalised"] != true {
		t.Fatalf("process action: %v", f)
	}
	// Unknown tools keep no fields.
	f = eventFields(t, mustNormalise(t, callJSON("github__create_issue", `{"path":"a","url_host":"x.io"}`)))
	if len(f) != 0 {
		t.Fatalf("unknown tool fields: %v", f)
	}
	// A secret in the tool name drops the tool's allowlist with it.
	e = mustNormalise(t, callJSON(teGHToken, `{"path":"a"}`))
	f = eventFields(t, e)
	if e.Tool != "?" || f["path"] != nil || f["normalised"] != true {
		t.Fatalf("secret tool: %q %v", e.Tool, f)
	}
	// The runtime's own normalised flag is kept.
	f = eventFields(t, mustNormalise(t, callJSON("read", `{"path":"a","normalised":true}`)))
	if f["normalised"] != true {
		t.Fatalf("runtime normalised flag: %v", f)
	}
}

func TestNormaliseToolEventColumns(t *testing.T) {
	t.Parallel()
	e := mustNormalise(t, `{"seq":5,"kind":"call","tool":"","call_id":"MODEL-ID","origin":"chat","parent_seq":9,
		"start_seq":4,"duration_ms":999999999999,"ok":"yes","error_class":"weird","args_bytes":1e3,
		"result_bytes":-1,"started_at":"not a time","extra":"ignored"}`)
	if e.Tool != "?" || e.CallID != "?" || e.Origin != domain.ToolEventOriginTask || e.ParentSeq != nil {
		t.Fatalf("strings: %+v", e)
	}
	if e.StartSeq == nil || *e.StartSeq != 4 || *e.DurationMS != toolEventMaxDuration || e.OK != nil {
		t.Fatalf("ints: %+v", e)
	}
	if e.ErrorClass != "other" || *e.ArgsBytes != 1000 || *e.ResultBytes != 0 || e.StartedAt != nil {
		t.Fatalf("rest: %+v", e)
	}
	if eventFields(t, e)["normalised"] != true {
		t.Fatal("normalised not set")
	}

	e = mustNormalise(t, `{"seq":5,"kind":"call","tool":"exec","call_id":"`+teCallID+`","origin":"task_subagent",
		"parent_seq":2,"error_class":"audit_unavailable","started_at":"2026-12-14T10:00:00Z"}`)
	if e.Origin != domain.ToolEventOriginTaskSubagent || *e.ParentSeq != 2 || e.ErrorClass != "audit_unavailable" || e.StartedAt == nil {
		t.Fatalf("valid columns: %+v", e)
	}
	if _, ok := eventFields(t, e)["normalised"]; ok {
		t.Fatal("clean event marked normalised")
	}
}

func TestNormaliseToolEventOpenStartClose(t *testing.T) {
	t.Parallel()
	e := mustNormalise(t, `{"seq":0,"kind":"open","tool":"exec","fields":{"runtime_version":"0.1.7+dev","host":"x"}}`)
	f := eventFields(t, e)
	if e.Tool != "" || f["runtime_version"] != "0.1.7+dev" || len(f) != 1 {
		t.Fatalf("open: %q %v", e.Tool, f)
	}
	f = eventFields(t, mustNormalise(t, `{"seq":0,"kind":"open","fields":{"runtime_version":"`+strings.Repeat("1", 33)+`"}}`))
	if f["runtime_version"] != "?" {
		t.Fatalf("long version: %v", f)
	}
	e = mustNormalise(t, `{"seq":4,"kind":"start","tool":"exec","call_id":"`+teCallID+`","start_seq":1,"ok":true,
		"fields":{"argv0":"/usr/bin/git","cmd_bytes":10,"exit_code":1}}`)
	f = eventFields(t, e)
	if e.StartSeq != nil || e.OK != nil || f["argv0"] != "?" || f["exit_code"] != nil || f["cmd_bytes"] != float64(10) {
		t.Fatalf("start: %+v %v", e, f)
	}
	f = eventFields(t, mustNormalise(t, `{"seq":4,"kind":"close","fields":{"last_seq":3,"reason":"crashed"}}`))
	if f["last_seq"] != float64(3) || f["reason"] != "error" {
		t.Fatalf("close: %v", f)
	}
}

func TestNormaliseToolEventInvalidRules(t *testing.T) {
	t.Parallel()
	bad := map[string]string{
		"not an object":         `[1,2]`,
		"missing seq":           `{"kind":"call","tool":"exec"}`,
		"negative seq":          `{"seq":-1,"kind":"call","tool":"exec"}`,
		"fractional seq":        `{"seq":1.5,"kind":"call","tool":"exec"}`,
		"string seq":            `{"seq":"1","kind":"call","tool":"exec"}`,
		"seq past int32":        `{"seq":2147483648,"kind":"call","tool":"exec"}`,
		"unknown kind":          `{"seq":1,"kind":"end"}`,
		"open not at 0":         `{"seq":1,"kind":"open"}`,
		"call at 0":             `{"seq":0,"kind":"call","tool":"exec"}`,
		"close at 0":            `{"seq":0,"kind":"close","fields":{"last_seq":-1}}`,
		"close last_seq wrong":  `{"seq":5,"kind":"close","fields":{"last_seq":3}}`,
		"close last_seq absent": `{"seq":5,"kind":"close","fields":{}}`,
		"start_seq not below":   `{"seq":5,"kind":"call","tool":"exec","start_seq":5}`,
		"parent_seq past int32": `{"seq":5,"kind":"call","tool":"exec","parent_seq":3000000000}`,
	}
	for name, raw := range bad {
		if _, ok := normaliseToolEvent(json.RawMessage(raw)); ok {
			t.Errorf("%s: accepted %s", name, raw)
		}
	}
}

func TestNormaliseToolEventsOneBadAmongGood(t *testing.T) {
	t.Parallel()
	raw := []json.RawMessage{
		json.RawMessage(`{"seq":0,"kind":"open"}`),
		json.RawMessage(callJSON("exec", `{"argv0":"`+teGHToken+`"}`)),
		json.RawMessage(`{"seq":7,"kind":"open"}`),
		json.RawMessage(`{"seq":4,"kind":"close","fields":{"last_seq":3}}`),
	}
	events, invalid := normaliseToolEvents(raw)
	if invalid != 1 || len(events) != 3 {
		t.Fatalf("events %d, invalid %d", len(events), invalid)
	}
	if f := eventFields(t, events[1]); f["argv0"] != "?" {
		t.Fatalf("secret argv0 kept: %v", f)
	}
}

func TestNormaliseToolEventOverTwoKiB(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat(" ", toolEventMaxRawBytes)
	e := mustNormalise(t, `{"seq":3,"kind":"call","tool":"read","call_id":"`+teCallID+`","origin":"task_subagent",
		"fields":{"path":"src/a.go","bytes":12}}`+pad)
	f := eventFields(t, e)
	if e.Tool != "?" || e.CallID != "?" || e.Origin != domain.ToolEventOriginTask || f["normalised"] != true {
		t.Fatalf("strings not blanked: %+v %v", e, f)
	}
	if _, ok := f["path"]; ok {
		t.Fatalf("allowlist of the blanked tool applied: %v", f)
	}
	// The close keeps its integer last_seq, so it is still valid.
	e = mustNormalise(t, `{"seq":4,"kind":"close","fields":{"last_seq":3,"reason":"complete"}}`+pad)
	if f := eventFields(t, e); f["reason"] != "error" || f["last_seq"] != float64(3) {
		t.Fatalf("close: %v", f)
	}
}

// teAWSSecret has the shape of an AWS secret access key (the documented
// example value): 40 base64 characters, two of them '/'.
const teAWSSecret = "wJalrXUtnFEMI" + "/K7MDENG/" + "bPxRfiCYEXAMPLEKEY"

// A secret split by ':' (or '.') in a tool name or argv0 is caught like
// one split by a dot.
func TestNormaliseToolNamesSplitSecrets(t *testing.T) {
	t.Parallel()
	joined := strings.ReplaceAll(teAWSSecret, "/", "")
	for _, in := range []string{
		joined[:20] + ":" + joined[20:],
		joined[:20] + "." + joined[20:],
		"ghp_AAAAAAAAA:BBBBBBBBBBBBBBBBBBBBBBBBBBB",
		"gh:p_AAAAAAAAAAAA",
		"x.ghp_" + strings.Repeat("A", 18) + ":" + strings.Repeat("B", 18),
		"a:" + teAWSKey[:10] + ":" + teAWSKey[10:],
	} {
		if got := normaliseToolName(in); got != toolEventPlaceholder {
			t.Errorf("normaliseToolName(%q) = %q, want %q", in, got, toolEventPlaceholder)
		}
	}
	for _, in := range []string{"mcp:github:create_issue", "board.claim", "node:20", "pip3.11"} {
		if got := normaliseToolName(in); got != in {
			t.Errorf("normaliseToolName(%q) = %q, want it unchanged", in, got)
		}
	}
}

// Paths: secrets split by '/', '.' or an invisible character are
// redacted (the joined pass); ordinary deep paths stay readable.
func TestNormaliseToolPathSplitSecrets(t *testing.T) {
	t.Parallel()
	joined := strings.ReplaceAll(teAWSSecret, "/", "")
	redacted := map[string]string{
		"notes/" + teAWSSecret + ".txt":                                           toolEventRedacted,
		"src/" + teAWSSecret:                                                      toolEventRedacted,
		"src/" + joined[:20] + "." + joined[20:]:                                  "src/" + toolEventRedacted,
		"src/ghp_AAAAAAAAA/BBBBBBBBBBBBBBBBBBBBBBBBBBB":                           toolEventRedacted,
		"a b/gh/p_" + strings.Repeat("A", 18) + "/" + strings.Repeat("B", 10):     "a " + toolEventRedacted, // the whole joined run
		"src/" + joined[:20] + "\u200B" + joined[20:]:                             "src/" + toolEventRedacted,
		"src/" + strings.Repeat("ab12", 5) + "\u200B" + strings.Repeat("cd34", 4): "src/" + toolEventRedacted,
	}
	for in, want := range redacted {
		if got := normaliseToolPath(in); got != want {
			t.Errorf("normaliseToolPath(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{
		"control-plane/internal/httpapi/tool_events_normalise_test.go",
		"control-plane/internal/storage/migrations/0078_task_tool_events.sql",
		"docs/adr/0024-in-pod-tool-call-audit.md",
		"web/src/components/settings/ResourcesTabPanel.tsx",
		"agent-runtime/tests/test_wire_tool_name_s303.py",
		"task-runner/src/desk-components/index.ts",
		"web/src/app/squads/[id]/tasks/[tid]/page.tsx",
		// A credential prefix across segments needs 20 characters
		// after it, so short directory names stay.
		"kb_articles/intro/page.md",
		"src/sk-components/foo/bar.ts",
	} {
		if got := normaliseToolPath(in); got != in {
			t.Errorf("normaliseToolPath(%q) = %q, want it unchanged", in, got)
		}
	}
}

// Invisible and reordering characters become U+FFFD before redaction.
func TestNormaliseToolPathHiddenCharacters(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"src/\u202Etxt.exe":   "src/\uFFFDtxt.exe",
		"a/b\u2028c":          "a/b\uFFFDc",
		"a/b\u2029c":          "a/b\uFFFDc",
		"a/\u200Bb\uFEFF.txt": "a/\uFFFDb\uFFFD.txt",
		"a/\u2066b\u2069":     "a/\uFFFDb\uFFFD",
		"a/b\U000E0041c":      "a/b\uFFFDc", // tag character
		"a/b\uFE0Fc":          "a/b\uFFFDc", // variation selector
		"docs/café.md":        "docs/café.md",
		"a/b\u00A0c":          "a/b\uFFFDc", // no-break space
		"a/b\u3164c":          "a/b\uFFFDc", // Hangul filler
		"a/b\u034Fc":          "a/b\uFFFDc", // combining grapheme joiner
		"a/b\u2800c":          "a/b\uFFFDc", // blank Braille pattern
		"a/b c":               "a/b c",
	}
	for in, want := range cases {
		if got := normaliseToolPath(in); got != want {
			t.Errorf("normaliseToolPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// An IPv6 zone is free text: "?". IPv6 literals are stored canonical.
func TestNormaliseURLHostIPv6(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"fe80::1%wjalrxutnfemi,k7mdengbpxrficyexamplekey":        "?",
		"[fe80::1%wjalrxutnfemi!k7mdeng!bpxrficyexamplekey]:443": "?",
		"[fe80::1%25eth0]:443":                                   "?",
		"fe80::1%eth0":                                           "?",
		"FE80::1":                                                "fe80::1",
		"2001:db8:0:0:0:0:0:1":                                   "2001:db8::1",
		// Eight full groups are 32 hex digits once the colons are
		// stripped: a hex token to the long-run rule.
		"2001:0db8:0000:0000:0000:0000:0000:0001": "?",
		"[2001:0DB8::0001]:8443":                  "[2001:db8::1]:8443",
		"[::1]":                                   "[::1]",
		"[1.2.3.4]":                               "?",
	}
	for in, want := range cases {
		if got := normaliseURLHost(in); got != want {
			t.Errorf("normaliseURLHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// Through the whole event: a path secret with '/' is not stored and the
// event is marked normalised.
func TestNormaliseToolEventPathSecretWithSlash(t *testing.T) {
	t.Parallel()
	e := mustNormalise(t, callJSON("read", `{"path":"notes/`+teAWSSecret+`.txt"}`))
	f := eventFields(t, e)
	if f["path"] != toolEventRedacted || f["normalised"] != true {
		t.Fatalf("fields: %v", f)
	}
}

// The redaction rule, field by field. (a) Credential shapes are checked
// on the whole field with '/', '.', ':' and invisible characters removed,
// before anything is replaced; a hit redacts the whole token run of a
// path and turns tool, argv0 and url_host into "?". (b) A run of 32+
// long-run characters is a secret only with an ASCII digit and an ASCII
// letter in it.
func TestToolEventRedactionRule(t *testing.T) {
	t.Parallel()
	const keep = "\x00keep" // want: unchanged
	// A 40-character base64 key without '/'.
	b64 := strings.ReplaceAll(teAWSSecret, "/", "+")
	hexDNS := "3f2a9c18b07d.44e0a1c2d3e4f5a6b7c8d9e0f1a2.attacker.example"
	normalisers := map[string]func(string) string{
		"tool": normaliseToolName, "argv0": normaliseToolName,
		"path": normaliseToolPath, "url_host": normaliseURLHost,
	}
	cases := []struct{ field, in, want string }{
		// Kept: long names without a digit, and short runs.
		{"tool", "mcp:playwright:browser_navigate_back", keep},
		{"tool", "mcp__playwright__browser_navigate_back", keep},
		{"argv0", "mcp__playwright__browser_navigate_back", keep},
		{"tool", "a_very_long_descriptive_file_name_for_unit_tests.py", keep},
		{"url_host", "skquad-api-server.skquad.svc.cluster.local", keep},
		{"url_host", "skquad-api-server.skquad.svc.cluster.local:8080", keep},
		{"path", "a_very_long_descriptive_file_name_for_unit_tests.py", keep},
		{"path", "src/components/Chat/MessageList2.tsx", keep},
		{"path", "mcp__playwright__browser_navigate_back/notes.md", keep},
		{"path", "control-plane/internal/storage/migrations/0078_task_tool_events.sql", keep},
		{"path", "build/" + strings.Repeat("1234567890", 4), keep}, // digits only
		{"tool", strings.Repeat("1234567890", 4), keep},
		// (a) A credential split across separators, checked before any
		// in-place replacement could cut it.
		{"path", "src/ghp_abcdefghij/klmnopqrstuvwxyz0123.txt", toolEventRedacted},
		{"path", "sk-proj-abcdefgh/ijklmnopqrstuvwxyz0123456789", toolEventRedacted},
		{"path", "a b/sk-proj-abcdefgh/ijklmnopqrstuvwxyz0123456789/x.txt", "a " + toolEventRedacted},
		{"path", "notes/Bearer abcdef.ghijkl.mnop", "notes/" + toolEventRedacted},
		{"tool", "ghp_abcdefghij.klmnopqrstuvwxyz0123", "?"},
		{"argv0", "sk-proj-abcdefgh:ijklmnopqrstuvwxyz0123456789", "?"},
		{"url_host", "ghp_abcdefghij.klmnopqrstuvwxyz0123.example.com", "?"},
		// (b) An AWS secret-style key with '/' in it.
		{"path", "src/" + teAWSSecret, toolEventRedacted},
		{"path", "notes/" + teAWSSecret + ".txt", toolEventRedacted},
		{"tool", teAWSSecret, "?"},
		{"url_host", teAWSSecret, "?"},
		// (b) A 40-hex token split across DNS labels.
		{"url_host", hexDNS, "?"},
		{"url_host", hexDNS + ":443", "?"},
		{"tool", hexDNS, "?"},
		{"path", "dl/" + hexDNS, "dl/" + toolEventRedacted},
		// (b) A 40-character base64 key split by a zero-width space.
		{"path", "src/" + b64[:20] + "\u200B" + b64[20:], "src/" + toolEventRedacted},
		{"tool", b64[:20] + "\u200B" + b64[20:], "?"},
		{"url_host", b64[:20] + "\u200B" + b64[20:], "?"},
		// (b) One piece that is a secret on its own is replaced in place.
		{"path", "build/out/3f2a9c18b07d44e0a1c2d3e4f5a6b7c8d9e0f1a2.log", "build/out/" + toolEventRedacted + ".log"},
	}
	for _, c := range cases {
		want := c.want
		if want == keep {
			want = c.in
		}
		if got := normalisers[c.field](c.in); got != want {
			t.Errorf("%s %q = %q, want %q", c.field, c.in, got, want)
		}
	}
}

// Joined checks on paths. A long run that crosses a '/' redacts the whole
// token run, whatever its alphabet; one seen only inside a '/'-segment
// (across '.', ':', a hidden or look-alike character or a %XX escape)
// replaces that segment and keeps the directories. Names that read as
// words end a cross-'/' chain, so ordinary deep paths stay readable.
func TestNormaliseToolPathJoinedChecks(t *testing.T) {
	t.Parallel()
	const keep = "\x00keep"
	hex := "3f2a9c18b07d44e0a1c2" + "d3e4f5a6b7c8d9e0f1a2"
	cases := map[string]string{
		// Split by '/': any long-run alphabet, not only base64.
		hex[:20] + "/" + hex[20:]:                                       toolEventRedacted,
		"x/" + hex[:20] + "/" + hex[20:] + "/y.txt":                     toolEventRedacted,
		"a1b2c3d4e5f60718/293a4b5c6d7e8f90":                             toolEventRedacted,
		"ABCD1234EFGH5678IJKL/9012MNOP3456QRST7890":                     toolEventRedacted,
		"aB3dE5fG7hI9jK1lM_nO/pQ2rS4tU6vW8xY0zA1bC3dE":                  toolEventRedacted,
		"aB3dE5fG7hI9jK1lM-nO/pQ2rS4tU6vW8xY0zA1bC3dE":                  toolEventRedacted,
		"ghp_aBcDeFgHi/-JkLmNoPqRsTuVwXyZ0123456789":                    toolEventRedacted,
		"x_sk-proj-Ab3dEf_Gh5/jKlMn-Op7qRsT/uV9wXyZ_aB1cDeFgH-iJ2kLmNo": toolEventRedacted,
		"x_ghp_abcdefghij/klmnopqrstuvwxyz0123.txt":                     toolEventRedacted,
		"xoxb-1234567890-1234567/890123-AbCdEfGhIjKlMnOpQrStUvWx":       toolEventRedacted,
		hex[:16] + "/abcdef/" + hex[16:]:                                toolEventRedacted, // a short digit-free piece between
		// Hidden and look-alike characters split nothing.
		hex[:20] + "\u3164" + hex[20:]:                  toolEventRedacted, // Hangul filler
		hex[:20] + "\u034F" + hex[20:]:                  toolEventRedacted, // combining grapheme joiner
		hex[:20] + "\uFFA0" + hex[20:]:                  toolEventRedacted,
		hex[:20] + "\u115F" + hex[20:]:                  toolEventRedacted,
		hex[:20] + "\u2800" + hex[20:]:                  toolEventRedacted, // blank Braille pattern
		hex[:20] + "\u00A0" + hex[20:]:                  toolEventRedacted,
		hex[:20] + "\u0435" + hex[20:]:                  toolEventRedacted, // Cyrillic e
		"ghp_aBcDeFgHi\u0408kLmNoPqRsTuVwXyZ0123456789": toolEventRedacted, // Cyrillic J
		// Percent escapes of token characters split nothing.
		"wJalrXUtnFEMI%2FK7MDENG%2BbPxRfiCYEXAMPLEKEY": toolEventRedacted,
		hex[:20] + "%2E" + hex[20:]:                    toolEventRedacted,
		// Bearer after any white space.
		"notes/Bearer\tabcdefghijklmnop12":     "notes/" + toolEventRedacted,
		"notes/Bearer\u00A0abcdefghijklmnop12": "notes/" + toolEventRedacted,
		// A hit inside one segment replaces only that segment.
		"tests/__pycache__/test_tool_events_normalise.cpython-312.pyc":                "tests/__pycache__/" + toolEventRedacted + ".pyc",
		"lib/python3.12/site-packages/google_cloud_storage-2.14.0.dist-info/METADATA": "lib/python3.12/site-packages/" + toolEventRedacted + "/METADATA",
		// Kept: a short extension is left out of the in-segment join, and
		// word-like names end a cross-'/' chain.
		"control-plane/internal/storage/migrations/0014_drop_legacy_llm_provider.sql": keep,
		"docs/adr/0013-embedder-runtime-selection.md":                                 keep,
		"operator/internal/controller/agent_controller_pvc_s261_test.go":              keep,
		"web/src/components/Chat/MessageList2.tsx":                                    keep,
		"app/src/components/Chat/MessageList2.tsx":                                    keep,
		"web/src/components/Settings/Resources/AddMcpServerDialog2.tsx":               keep,
		"packages/designSystem/formControls/DatePicker2/index.tsx":                    keep,
		"node_modules/d3-interpolate/dist/d3-interpolate.js":                          keep,
		"node_modules/@next/swc-linux-x64-musl/next-swc.linux-x64-musl.node":          keep,
		"lib/python3.11/site-packages/foo/bar.py":                                     keep,
		"Python-3.12.4/Lib/asyncio/base_events.py":                                    keep,
		"docs/My%20Quarterly%20Business%20Review%202024.pdf":                          keep,
		"docs/café.md": keep,
		"会議メモ2024年12月14日_project_alpha_kickoff_notes.md":                 keep,
		"node_modules/es-abstract/2022/UTF16SurrogatePairToCodePoint.js": keep,
		"googleapis/api/area120tables/v1alpha1/area120tables-gen.go":     keep,
		"s2a-go/internal/v2/fakes2av2_server/fakes2av2_server.go":        keep,
		"circl/sign/ed25519/testdata/wycheproof_Ed25519.json.gz":         keep,
		"apps/webApp/userSettings/ProfileCard2.tsx":                      keep,
		"MyCompany/MyProduct/ViewModels/MainViewModel2.cs":               keep,
		// A segment that is a secret on its own does not join its
		// neighbours (a Go pseudo-version holds a commit hash).
		"reflect2@v1.0.3-0.20250322232337-35a7c28c31ee/relfect2_amd64p32.s": "reflect2@" + toolEventRedacted + "/relfect2_amd64p32.s",
		// A piece of up to 3 characters at the end of a chain joins it.
		"x/" + hex[:29] + "/" + hex[29:32] + ".txt": toolEventRedacted,
	}
	for in, want := range cases {
		if want == keep {
			want = in
		}
		if got := normaliseToolPath(in); got != want {
			t.Errorf("normaliseToolPath(%q) = %q, want %q", in, got, want)
		}
	}
}
