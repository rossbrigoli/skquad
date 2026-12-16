package httpapi

// ADR-0024 D3/D5: validation and normalisation of in-pod tool-call events.
//
// The control plane never trusts the runtime: every event is validated
// and normalised here even though the runtime applies the same rules
// before sending. Model-influenced values are normalised per event and
// never reject the batch; only structural faults (D5 step 5) skip an
// event as invalid. A replaced value sets fields.normalised = true.

import (
	"bytes"
	"encoding/json"
	"math"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	// toolEventMaxRawBytes: an event whose JSON is larger has every
	// string replaced by "?" before it is normalised.
	toolEventMaxRawBytes = 2048
	toolEventMaxPath     = 256
	toolEventMaxHost     = 253
	toolEventMaxVersion  = 32
	toolEventMaxDuration = 24 * 60 * 60 * 1000 // ms
	toolEventMaxInt32    = math.MaxInt32
	// Exit codes keep their sign: a process killed by a signal reports
	// a negative code.
	toolEventMaxExitCode = 255

	toolEventPlaceholder      = "?"
	toolEventOutsideWorkspace = "<outside-workspace>"
	toolEventRedacted         = "[REDACTED]"
)

var (
	toolEventNameRe    = regexp.MustCompile(`^[A-Za-z0-9_.:+-]{1,64}$`)
	toolEventCallIDRe  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	toolEventVersionRe = regexp.MustCompile(`^[0-9A-Za-z.+-]+$`)
	toolEventLabelRe   = regexp.MustCompile(`^[a-z0-9_-]{1,31}$`)
	toolEventPortRe    = regexp.MustCompile(`^[0-9]{1,5}$`)

	// Credential shapes, ported from the agent runtime's redactor
	// (builtin_tools.py _SECRET_VALUE_RES).
	toolEventSecretREs = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{12,}`),
		regexp.MustCompile(`(?i)\bbearer\s+[a-z0-9._\-]{12,}`),
		regexp.MustCompile(`\b(?:kb|squ|ghp|gho|ghu|ghs|ghr|xox[baprs])_[A-Za-z0-9]{10,}`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_\-]{10,}`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	}
	// toolEventLongRunRe is the generic long-run rule: a run of 32+
	// characters of this class is a secret only if it holds an ASCII
	// digit and an ASCII letter (isLongRunSecret), so long descriptive
	// names stay readable.
	toolEventLongRunRe = regexp.MustCompile(`[A-Za-z0-9+/=_-]{32,}`)
	// toolEventPathRunRe is the long-run rule inside one path segment
	// ('/' left out: it is the path separator).
	toolEventPathRunRe = regexp.MustCompile(`[A-Za-z0-9+=_-]{32,}`)
	// toolEventPathTokenRe is a token run of a path: the long-run class
	// plus what a secret can be split by. That is '/', '.', ':', U+FFFD
	// (what an invisible character became), a %XX escape of a token
	// character or separator (pctJoinerAt), and a non-ASCII character
	// outside the CJK scripts (isConfusableJoiner: a look-alike letter
	// such as Cyrillic 'е'). The stored text keeps them; the joined checks
	// read across them.
	toolEventPathTokenRe = regexp.MustCompile(
		`(?:[A-Za-z0-9+/=_.:-]|%(?:2[BDEFbdef]|3[0-9ADad]|[46][1-9A-Fa-f]|[57][0-9Aa]|5[Ff])` +
			`|[^\x00-\x7F\p{Han}\p{Hiragana}\p{Katakana}\p{Hangul}\p{Bopomofo}])+`)
	// toolEventPathBearerRe is the Bearer shape over a whole path: the
	// word, white space (a tab or a no-break space is U+FFFD by now), then
	// a token run (checked with its separators removed).
	toolEventPathBearerRe  = regexp.MustCompile(`(?i)\bbearer[\s\x{00A0}\x{FFFD}]+([A-Za-z0-9+/=_.:\x{FFFD}-]+)`)
	toolEventBearerTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{12}`)
	// toolEventWordLikeRe is a piece of a name (between non-alphanumeric
	// characters) that reads as a word: all capitals, or lower case or
	// capitalised with camel-case humps that each hold a vowel, then up
	// to 5 digits ("MessageList2", "PairToCodePoint", "es2015",
	// "ed25519"); or up to 5 digits. isWordLike also takes short pieces
	// and words with digits inside ("v1alpha1").
	toolEventWordLikeRe = regexp.MustCompile(`^(?:(?:[A-Z]+|[A-Za-z][a-z]*` + toolEventHumps + `)[0-9]{0,5}|[0-9]{1,5})$`)
	// toolEventWordRunRe is a run of 2+ letters inside such a word: lower
	// case or capitalised, with camel-case humps that hold a vowel.
	toolEventWordRunRe = regexp.MustCompile(`^[A-Za-z][a-z]+` + toolEventHumps + `$`)
	// toolEventNonRunRe matches what hasSecret strips (everything outside
	// the long-run class, such as '.' and ':').
	toolEventNonRunRe = regexp.MustCompile(`[^A-Za-z0-9+/=_-]+`)

	// toolEventSplitSecretREs are the credential shapes, anchored, that a
	// split secret is read against with its joiners skipped
	// (splitCredentialAt). They ask for 20 characters after the prefix
	// (real tokens of these kinds are longer) where the unsplit redactor
	// asks for 10 or 12, so a directory such as "kb_articles/intro" is
	// not read as a token. Each needs at most 31 bytes to match; Bearer
	// is left out because it needs whitespace, which no joined pass joins.
	toolEventSplitSecretREs = []*regexp.Regexp{
		regexp.MustCompile(`^sk-[A-Za-z0-9_\-]{20}`),
		regexp.MustCompile(`^(?:kb|squ|ghp|gho|ghu|ghs|ghr|xox[baprs])_[A-Za-z0-9]{20}`),
		regexp.MustCompile(`^github_pat_[A-Za-z0-9_\-]{20}`),
		regexp.MustCompile(`^AKIA[0-9A-Z]{16}`),
	}
)

// toolEventHumps is a run of camel-case humps, each a capital and lower
// case letters with a vowel among them ("Or", "Point", "Id", not "Rq").
const toolEventHumps = `(?:[A-Z][a-z]*[aeiouy][a-z]*|[AEIOUY][a-z]+)*`

// toolEventSplitWindow is how many joined bytes splitCredentialAt reads:
// enough for the longest anchored shape above.
const toolEventSplitWindow = 32

// toolEventSplitInitials are the first bytes of the shapes above; any
// other start is skipped without reading a window.
const toolEventSplitInitials = "skgxA"

var (
	toolEventErrorClasses = map[string]bool{
		"": true, "tool_error": true, "exception": true, "unknown_tool": true,
		"denied": true, "abandoned": true, "audit_unavailable": true,
	}
	toolEventCloseReasons = map[string]bool{
		"complete": true, "blocked": true, "error": true, "timeout": true, "disk_full": true,
	}
	// ADR-0028 D4: the exec tier a call ran under.
	toolEventExecTiers = map[string]bool{"low": true, "medium": true, "high": true}
	// ADR-0028 D3: how a call at tier high got the owner's approval.
	toolEventExecApprovals = map[string]bool{
		"auto": true, "once": true, "standing": true, "denied": true, "timeout": true, "error": true,
	}
	toolEventProcessActions = map[string]bool{
		"list": true, "poll": true, "log": true, "write": true, "kill": true, "clear": true,
	}
	toolEventBrowserActions = map[string]bool{
		"open": true, "snapshot": true, "screenshot": true, "click": true, "type": true, "close": true,
	}
)

// hasCredential reports a credential shape anywhere in s.
func hasCredential(s string) bool {
	for _, rx := range toolEventSecretREs {
		if rx.MatchString(s) {
			return true
		}
	}
	return false
}

// isLongRunSecret reports whether a long run counts as a secret: it
// holds at least one ASCII digit and one ASCII letter. A run of letters
// and '_' (a descriptive name) or of digits alone is not one.
func isLongRunSecret(run string) bool {
	var digit, letter bool
	for i := 0; i < len(run); i++ {
		switch b := run[i]; {
		case b >= '0' && b <= '9':
			digit = true
		case (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z'):
			letter = true
		}
		if digit && letter {
			return true
		}
	}
	return false
}

// hasLongRunSecret reports a match of re in s that isLongRunSecret.
func hasLongRunSecret(s string, re *regexp.Regexp) bool {
	for _, run := range re.FindAllString(s, -1) {
		if isLongRunSecret(run) {
			return true
		}
	}
	return false
}

// hasSecret is the rule for tool, argv0 and url_host: a credential shape
// or a long-run secret on s, or on s with every character outside the
// long-run class removed ('.' and ':' in a name; '.', ':' and brackets
// in a host), so a secret split across labels or name parts is still
// caught; a credential prefix right after a split point counts too.
func hasSecret(s string) bool {
	stripped := toolEventNonRunRe.ReplaceAllString(s, "")
	return hasCredential(s) || hasCredential(stripped) ||
		splitCredential(s, func(r rune) bool { return !isLongRunRune(r) }) ||
		hasLongRunSecret(s, toolEventLongRunRe) || hasLongRunSecret(stripped, toolEventLongRunRe)
}

func isLongRunRune(r rune) bool {
	return r < utf8.RuneSelf && (r == '+' || r == '/' || r == '=' || r == '_' || r == '-' ||
		(r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'))
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// splitCredential reports a credential shape that starts where the
// unsplit redactor would look (the start, or after a non-word character
// such as a joiner, '-' or '+') and matches once the joiners after it
// are skipped. Linear: each start reads at most toolEventSplitWindow
// bytes.
func splitCredential(s string, joiner func(rune) bool) bool {
	for i := 0; i < len(s); i++ {
		if (i > 0 && isWordByte(s[i-1])) || strings.IndexByte(toolEventSplitInitials, s[i]) < 0 {
			continue
		}
		if splitCredentialAt(s[i:], joiner) {
			return true
		}
	}
	return false
}

func splitCredentialAt(s string, joiner func(rune) bool) bool {
	var buf [toolEventSplitWindow + utf8.UTFMax]byte
	w := buf[:0]
	for _, r := range s {
		if len(w) >= toolEventSplitWindow {
			break
		}
		if joiner(r) {
			continue
		}
		w = utf8.AppendRune(w, r)
	}
	for _, rx := range toolEventSplitSecretREs {
		if rx.Match(w) {
			return true
		}
	}
	return false
}

// normaliseToolName applies the tool/argv0 rule: redacted (with the
// stripped pass, see hasSecret), then ^[A-Za-z0-9_.:+-]{1,64}$ or "?".
func normaliseToolName(s string) string {
	if hasSecret(s) || !toolEventNameRe.MatchString(s) {
		return toolEventPlaceholder
	}
	return s
}

// normaliseToolPath makes a path workspace-relative and safe to show:
// control and invisible characters become U+FFFD, absolute or escaping
// paths become "<outside-workspace>", secrets are redacted
// (redactToolPath), and the result is at most 256 bytes.
func normaliseToolPath(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if isHiddenRune(r) {
			return '�'
		}
		return r
	}, s)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, `\`) || strings.HasPrefix(s, "~") || hasDriveLetter(s) {
		return toolEventOutsideWorkspace
	}
	c := path.Clean(strings.ReplaceAll(s, `\`, "/"))
	if c == ".." || strings.HasPrefix(c, "../") {
		return toolEventOutsideWorkspace
	}
	return truncateUTF8(redactToolPath(c), toolEventMaxPath)
}

// isHiddenRune reports a character a path must not carry as is: control
// characters (Cc), format characters (Cf: zero-width, bidi overrides,
// tag characters), line and paragraph separators, variation selectors,
// other default-ignorable characters (the combining grapheme joiner, the
// Hangul fillers), the blank Braille pattern and every space but U+0020
// (no-break, ideographic, en/em and the like). They render invisibly,
// as a plain space or reorder text, so they could hide a split secret or
// spoof a name in the task view.
func isHiddenRune(r rune) bool {
	return unicode.IsControl(r) || r == '\u2800' || (r != ' ' && unicode.Is(unicode.Zs, r)) ||
		unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector,
			unicode.Other_Default_Ignorable_Code_Point)
}

// isConfusableJoiner reports a non-ASCII character a path's joined checks
// read across: U+FFFD (a hidden character) and any character outside the
// CJK scripts, so a look-alike letter (Cyrillic 'е' for 'e') cannot split
// a token that renders unbroken. CJK text is left out: it has no Latin
// look-alikes, and a name such as "2024年12月14日_notes" is not one run.
func isConfusableJoiner(r rune) bool {
	return r >= utf8.RuneSelf && !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
}

// pctJoinerAt reports a %XX escape at s[i] that decodes to a long-run
// character or a separator ("%2F", "%2B", "%2E"): the joined checks read
// across it. "%20" (a space) is not one.
func pctJoinerAt(s string, i int) bool {
	if i+2 >= len(s) || s[i] != '%' {
		return false
	}
	hi, ok1 := unhex(s[i+1])
	lo, ok2 := unhex(s[i+2])
	c := rune(hi<<4 | lo)
	return ok1 && ok2 && (isLongRunRune(c) || c == '.' || c == ':')
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// redactToolPath redacts a cleaned path. The credential checks run first
// and on the whole token run, so no earlier in-place replacement can cut
// a split secret into a remainder the later checks no longer recognise.
//
//  1. Bearer: the word, white space and a token run whose first 12
//     characters, separators removed, are [A-Za-z0-9_-]: the whole match.
//  2. Per token run (toolEventPathTokenRe), in this order:
//     a. a credential shape in the run as is, or one that matches once
//     the separators are skipped (splitCredential, 20 characters after
//     the prefix): the whole run;
//     b. a long-run secret that spans a '/' (pathRunCrossesSlash): the
//     whole run;
//     c. per '/'-segment: a piece between separators that is a long-run
//     secret on its own is replaced in place (build/[REDACTED].log); a
//     long-run secret seen only with the segment's separators removed
//     replaces the segment and keeps a short extension
//     (tests/[REDACTED].pyc). The directories stay readable.
func redactToolPath(c string) string {
	c = toolEventPathBearerRe.ReplaceAllStringFunc(c, func(m string) string {
		tok := toolEventPathBearerRe.FindStringSubmatch(m)[1]
		if toolEventBearerTokenRe.MatchString(stripPathJoiners(tok, true)) {
			return toolEventRedacted
		}
		return m
	})
	return toolEventPathTokenRe.ReplaceAllStringFunc(c, redactPathToken)
}

func isPathJoiner(r rune) bool { return r == '/' || r == '.' || r == ':' || isConfusableJoiner(r) }

// stripPathJoiners removes the separators of a path piece: '.', ':',
// isConfusableJoiner characters, pctJoinerAt escapes and, with slash, '/'.
func stripPathJoiners(s string, slash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '%' && pctJoinerAt(s, i):
			i += 3
		case c >= utf8.RuneSelf:
			r, n := utf8.DecodeRuneInString(s[i:])
			if !isConfusableJoiner(r) {
				b.WriteString(s[i : i+n])
			}
			i += n
		default:
			if c != '.' && c != ':' && (!slash || c != '/') {
				b.WriteByte(c)
			}
			i++
		}
	}
	return b.String()
}

// splitExtension splits off a short extension: a last '.'-piece of one
// to four ASCII letters after a non-empty name. The joined checks leave
// it out, so "0014_drop_legacy_llm_provider.sql" is not one 32-character
// run; what that can leak is at most four letters and no digit.
func splitExtension(seg string) (string, string) {
	i := strings.LastIndexByte(seg, '.')
	if i <= 0 || len(seg)-i-1 < 1 || len(seg)-i-1 > 4 {
		return seg, ""
	}
	for j := i + 1; j < len(seg); j++ {
		if c := seg[j] | 0x20; c < 'a' || c > 'z' {
			return seg, ""
		}
	}
	return seg[:i], seg[i:]
}

// redactPathToken applies step 2 of redactToolPath to one token run.
func redactPathToken(run string) string {
	if hasCredential(run) || splitCredential(run, isPathJoiner) {
		return toolEventRedacted
	}
	segs := strings.Split(run, "/")
	// Pieces that are secrets on their own are masked with a non-class
	// byte, so the joined checks see only what they do not explain.
	masked := make([]string, len(segs))
	for i, seg := range segs {
		masked[i] = replaceLongRunSecrets(seg, " ")
	}
	own, cross := ownSecretSegments(masked)
	if pathRunCrossesSlash(cross) {
		return toolEventRedacted
	}
	for i, seg := range segs {
		_, ext := splitExtension(masked[i])
		switch {
		case own[i]:
			segs[i] = toolEventRedacted + ext
		case masked[i] != seg:
			segs[i] = replaceLongRunSecrets(seg, toolEventRedacted)
		}
	}
	return strings.Join(segs, "/")
}

// replaceLongRunSecrets replaces each path run of seg that is a
// long-run secret on its own with repl.
func replaceLongRunSecrets(seg, repl string) string {
	return toolEventPathRunRe.ReplaceAllStringFunc(seg, func(p string) string {
		if isLongRunSecret(p) {
			return repl
		}
		return p
	})
}

// ownSecretSegments marks the masked segments with a long-run secret of
// their own (separators removed): each is replaced on its own, and the
// cross-'/' check sees it as masked (cross).
func ownSecretSegments(masked []string) (own []bool, cross []string) {
	own = make([]bool, len(masked))
	cross = make([]string, len(masked))
	for i := range masked {
		body, _ := splitExtension(masked[i])
		own[i] = hasLongRunSecret(stripPathJoiners(body, false), toolEventPathRunRe)
		cross[i] = masked[i]
		if own[i] {
			cross[i] = " "
		}
	}
	return own, cross
}

// pathRunCrossesSlash reports a long-run secret that spans a '/' of a
// token run (its '/'-segments, with pieces and segments that are secrets
// on their own masked). Joining every segment would redact any deep path
// with a digit in it (".../migrations/0078_..."), so only segments that
// may be pieces of a token are joined (pathSegmentClass): a chain of
// fragments, where one short segment may sit between two of them (up to
// 3 characters or 8 hex digits) or at either end (up to 3 characters),
// and the segment right after one with a credential prefix always joins
// (the rest of the credential). A fragment equal to the one before it
// ("fakes2av2_server/fakes2av2_server.go", a Go package and its file)
// starts a new chain. Each segment is read with its separators and short
// extension removed; a hit is a 32+ run with a digit and a letter that
// crosses a segment boundary. Names such as "components", "Chat",
// "MessageList2", "site-packages", "d3-interpolate" or "v1alpha1" are
// word-like, so they end a chain.
func pathRunCrossesSlash(segs []string) bool {
	var c slashChain
	afterPrefix := false
	for _, seg := range segs {
		body, _ := splitExtension(seg)
		s := stripPathJoiners(body, false)
		class, prefix := pathSegmentClass(seg, s)
		if afterPrefix {
			class = segFragment
		}
		afterPrefix = prefix
		var hit bool
		switch class {
		case segFragment:
			hit = c.addFragment(s)
		case segShort:
			hit = c.addShort(s)
		default:
			hit = c.flush()
		}
		if hit {
			return true
		}
	}
	return c.flush()
}

// slashChain is pathRunCrossesSlash's chain of fragments, with a short
// segment pending until the next segment says whether it joins.
type slashChain struct {
	chain   []string
	pend    string
	pending bool
}

// flush ends the chain (a pending short segment of up to 3 characters
// joins its end) and reports a crossing long-run secret in it.
func (c *slashChain) flush() bool {
	if c.pending && len(c.chain) > 0 && len(c.pend) <= 3 {
		c.chain = append(c.chain, c.pend)
	}
	hit := len(c.chain) >= 2 && chainHasCrossingRun(c.chain)
	c.chain, c.pending = c.chain[:0], false
	return hit
}

// addFragment adds a fragment. One equal to the fragment before it ends
// the chain first; a pending short segment joins between two fragments,
// or at the start when it is up to 3 characters.
func (c *slashChain) addFragment(s string) bool {
	if !c.pending && len(c.chain) > 0 && c.chain[len(c.chain)-1] == s && c.flush() {
		return true
	}
	if c.pending && (len(c.chain) > 0 || len(c.pend) <= 3) {
		c.chain = append(c.chain, c.pend)
	}
	c.pending = false
	c.chain = append(c.chain, s)
	return false
}

// addShort holds a short segment pending; a second one in a row ends the
// chain first.
func (c *slashChain) addShort(s string) bool {
	if c.pending && len(c.chain) > 0 && c.flush() {
		return true
	}
	c.pend, c.pending = s, true
	return false
}

const (
	segOther = iota
	segFragment
	segShort
)

// toolEventCredentialPrefixes start a credential that a '/' may split.
var toolEventCredentialPrefixes = []string{
	"sk-", "kb_", "squ_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xox", "AKIA",
}

// pathSegmentClass sorts a '/'-segment (seg; s is seg with separators and
// short extension removed) for pathRunCrossesSlash:
//   - a fragment holds a piece (split at every non-alphanumeric
//     character) that is not word-like (isWordLike), or a credential
//     prefix (prefix);
//   - a short segment is up to 3 characters, or up to 8 hex digits: a
//     piece of a token too short to tell from a name;
//   - anything else (a name) ends a chain.
func pathSegmentClass(seg, s string) (class int, prefix bool) {
	for _, p := range toolEventCredentialPrefixes {
		if strings.Contains(seg, p) {
			return segFragment, true
		}
	}
	switch {
	case strings.TrimSpace(s) == "" && s != "":
		return segOther, false // masked: a secret on its own
	case hasNonWordPiece(seg):
		return segFragment, false
	case s != "" && (len(s) <= 3 || (len(s) <= 8 && isHexOnly(s))):
		return segShort, false
	}
	return segOther, false
}

func hasNonWordPiece(s string) bool {
	isAlnum := func(r rune) bool {
		return r < utf8.RuneSelf && ((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'))
	}
	for _, piece := range strings.FieldsFunc(s, func(r rune) bool { return !isAlnum(r) }) {
		if !isWordLike(piece) {
			return true
		}
	}
	return false
}

// isWordLike reports an alphanumeric piece that reads as a word: up to 3
// characters ("x64"), toolEventWordLikeRe, or at most two runs of up to 5
// digits between letter runs that each read as a word (after an optional
// single leading letter: toolEventWordRunRe, with a vowel) and that hold
// a letter outside a-f ("area120tables", "v1alpha1", "fakes2av2"). A
// random fragment rarely is one: hex ("44e0a1c2"), a code in capitals
// ("K7MDENG"), mixed-case base64 ("bIhsRqWtiLt") or a consonant run
// ("4tmx1jxz") is not.
func isWordLike(piece string) bool {
	if len(piece) <= 3 || toolEventWordLikeRe.MatchString(piece) {
		return true
	}
	digitRuns, nonHex := 0, false
	for i := 0; i < len(piece); {
		j := runEnd(piece, i)
		run := piece[i:j]
		if isASCIIDigit(piece[i]) {
			if digitRuns++; digitRuns > 2 || len(run) > 5 {
				return false
			}
		} else {
			nonHex = nonHex || hasNonHexLetter(run)
			if !letterRunOK(run, i == 0) {
				return false
			}
		}
		i = j
	}
	return nonHex
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

// runEnd returns the end of the digit run or non-digit run at s[i].
func runEnd(s string, i int) int {
	digit := isASCIIDigit(s[i])
	j := i
	for j < len(s) && isASCIIDigit(s[j]) == digit {
		j++
	}
	return j
}

// hasNonHexLetter reports a byte of run that folds above 'f'.
func hasNonHexLetter(run string) bool {
	for i := 0; i < len(run); i++ {
		if run[i]|0x20 > 'f' {
			return true
		}
	}
	return false
}

// letterRunOK accepts a letter run of isWordLike: a single leading
// letter (first: the run starts the piece) or a run that reads as a word.
func letterRunOK(run string, first bool) bool {
	return (first && len(run) == 1) || isWordRun(run)
}

// isWordRun reports a letter run that reads as a word:
// toolEventWordRunRe with a vowel.
func isWordRun(run string) bool {
	return toolEventWordRunRe.MatchString(run) && strings.ContainsAny(run, "aeiouyAEIOUY")
}

func isHexOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i] | 0x20; !(s[i] >= '0' && s[i] <= '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return s != ""
}

// chainHasCrossingRun joins the chain and reports a long-run secret in it
// that crosses a boundary between two of its segments.
func chainHasCrossingRun(chain []string) bool {
	joined := strings.Join(chain, "")
	for _, m := range toolEventPathRunRe.FindAllStringIndex(joined, -1) {
		if !isLongRunSecret(joined[m[0]:m[1]]) {
			continue
		}
		at := 0
		for _, s := range chain[:len(chain)-1] {
			at += len(s)
			if m[0] < at && at < m[1] {
				return true
			}
		}
	}
	return false
}

func hasDriveLetter(s string) bool {
	return len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z'))
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// normaliseURLHost keeps a bare host[:port] and nothing else. The
// redactor (hasSecret) runs before lowercasing (credential shapes are
// case-sensitive), on the value without its port: the port's digits
// would otherwise turn a long digit-free name into a long run with a
// digit. Userinfo, a path, a label of 32+ characters or an IPv6 zone
// gives "?". An IPv6 literal is stored in its canonical form.
func normaliseURLHost(s string) string {
	if !urlHostInputOK(s) {
		return toolEventPlaceholder
	}
	s = strings.ToLower(s)
	if !strings.HasPrefix(s, "[") && strings.Count(s, ":") > 1 {
		a, ok := plainIPv6(s)
		if !ok {
			return toolEventPlaceholder
		}
		return a.String()
	}
	host, port, ip6, ok := splitURLHost(s)
	if !ok || !urlPortOK(s, port) {
		return toolEventPlaceholder
	}
	if ip6.IsValid() {
		out := "[" + ip6.String() + "]"
		if port != "" {
			out += ":" + port
		}
		return out
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return s
	}
	if !hostLabelsOK(host) {
		return toolEventPlaceholder
	}
	return s
}

// urlHostInputOK rejects an empty or overlong value, one the redactor
// flags, one with a control, space or non-ASCII byte, and one with
// userinfo, a path, a query, a fragment or a backslash.
func urlHostInputOK(s string) bool {
	if s == "" || len(s) > toolEventMaxHost+6 || hasSecret(hostWithoutPort(s)) {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r >= 0x7f {
			return false
		}
	}
	return !strings.ContainsAny(s, `@/?#\`)
}

// splitURLHost splits a lowercased value that is not a bare IPv6 literal
// into host and port; ip6 is set for a bracketed IPv6 literal. ok=false
// for a bracket that is not closed, text after it that is not a port, or
// a bracketed value that is not a plain IPv6 address.
func splitURLHost(s string) (host, port string, ip6 netip.Addr, ok bool) {
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", "", netip.Addr{}, false
		}
		rest := s[end+1:]
		if rest != "" && !strings.HasPrefix(rest, ":") {
			return "", "", netip.Addr{}, false
		}
		a, ok := plainIPv6(s[1:end])
		if !ok {
			return "", "", netip.Addr{}, false
		}
		return s[1:end], strings.TrimPrefix(rest, ":"), a, true
	}
	if strings.Count(s, ":") == 1 {
		host, port, _ = strings.Cut(s, ":")
		return host, port, netip.Addr{}, true
	}
	return s, "", netip.Addr{}, true
}

// urlPortOK accepts no port, or a port of 1-5 digits in 1..65535. A
// trailing ':' with nothing after it is not a port.
func urlPortOK(s, port string) bool {
	if port == "" && !strings.HasSuffix(s, ":") {
		return true
	}
	if !toolEventPortRe.MatchString(port) {
		return false
	}
	n, _ := strconv.Atoi(port)
	return n >= 1 && n <= 65535
}

// hostLabelsOK accepts a name of at most toolEventMaxHost bytes whose
// labels (a trailing dot aside) all match toolEventLabelRe.
func hostLabelsOK(host string) bool {
	if host == "" || len(host) > toolEventMaxHost {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if !toolEventLabelRe.MatchString(label) {
			return false
		}
	}
	return true
}

// hostWithoutPort drops a trailing ":port" (1-5 digits) after a name, an
// IPv4 address or a bracketed IPv6 literal. A bare IPv6 literal keeps its
// last group: it is not a port.
func hostWithoutPort(s string) string {
	i := strings.LastIndexByte(s, ':')
	if i < 0 || (strings.Count(s, ":") > 1 && !strings.HasSuffix(s[:i], "]")) {
		return s
	}
	if toolEventPortRe.MatchString(s[i+1:]) {
		return s[:i]
	}
	return s
}

// plainIPv6 parses an IPv6 literal without a zone. A zone ("%eth0") is
// free text netip accepts unchecked, so it would carry up to the host
// limit of model-chosen characters past the label and long-run rules.
// The caller stores the canonical a.String(), not the text as sent.
func plainIPv6(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is6() || a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a, true
}

// rawToolEvent is one event as decoded leniently: unknown keys are kept
// only to be ignored.
type rawToolEvent map[string]json.RawMessage

// numState is the outcome of reading an integer.
type numState int

const (
	numMissing numState = iota // absent or null
	numOK
	numBad // present but not an integer
)

// readInt reads an integer, saturating at the int64 range. Integral
// floats (3.0, 1e3) are accepted; anything else is numBad.
func readInt(raw json.RawMessage) (int64, numState) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return 0, numMissing
	}
	if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, numBad
	}
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return n, numOK
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, numBad
	}
	if f != math.Trunc(f) {
		return 0, numBad
	}
	switch {
	case f >= math.MaxInt64:
		return math.MaxInt64, numOK
	case f <= math.MinInt64:
		return math.MinInt64, numOK
	}
	return int64(f), numOK
}

func readString(raw json.RawMessage) (string, numState) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", numMissing
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", numBad
	}
	return s, numOK
}

func readBool(raw json.RawMessage) (bool, numState) {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null":
		return false, numMissing
	case "true":
		return true, numOK
	case "false":
		return false, numOK
	}
	return false, numBad
}

func clampInt(n, lo, hi int64) int64 {
	return max(lo, min(hi, n))
}

// toolEventBuilder accumulates one normalised event.
type toolEventBuilder struct {
	raw        rawToolEvent
	fieldsIn   map[string]json.RawMessage
	fieldsOut  map[string]any
	normalised bool
}

// optInt reads an optional non-negative integer column, clamped to
// [0, hi]. Garbage becomes null; both set normalised.
func (b *toolEventBuilder) optInt(key string, hi int64) *int {
	n, st := readInt(b.raw[key])
	switch st {
	case numMissing:
		return nil
	case numBad:
		b.normalised = true
		return nil
	}
	c := clampInt(n, 0, hi)
	if c != n {
		b.normalised = true
	}
	v := int(c)
	return &v
}

func (b *toolEventBuilder) fieldInt(key string, lo, hi int64) {
	raw, ok := b.fieldsIn[key]
	if !ok {
		return
	}
	n, st := readInt(raw)
	switch st {
	case numMissing:
		return
	case numBad:
		b.normalised = true
		return
	}
	c := clampInt(n, lo, hi)
	if c != n {
		b.normalised = true
	}
	b.fieldsOut[key] = c
}

func (b *toolEventBuilder) fieldBool(key string) {
	raw, ok := b.fieldsIn[key]
	if !ok {
		return
	}
	v, st := readBool(raw)
	switch st {
	case numOK:
		b.fieldsOut[key] = v
	case numBad:
		b.normalised = true
	}
}

// fieldString normalises a string field with fn. A non-string value is
// dropped; a changed one sets normalised.
func (b *toolEventBuilder) fieldString(key string, fn func(string) string) (string, bool) {
	raw, ok := b.fieldsIn[key]
	if !ok {
		return "", false
	}
	s, st := readString(raw)
	switch st {
	case numMissing:
		return "", false
	case numBad:
		b.normalised = true
		return "", false
	}
	out := fn(s)
	if out != s {
		b.normalised = true
	}
	b.fieldsOut[key] = out
	return out, true
}

func enumOr(allowed map[string]bool, fallback string) func(string) string {
	return func(s string) string {
		if allowed[s] {
			return s
		}
		return fallback
	}
}

func (b *toolEventBuilder) execFields(call bool) {
	b.fieldString("argv0", normaliseToolName)
	b.fieldBool("background")
	b.fieldInt("cmd_bytes", 0, toolEventMaxInt32)
	if call {
		b.fieldInt("exit_code", -toolEventMaxExitCode, toolEventMaxExitCode)
		b.fieldBool("timed_out")
		b.fieldBool("denied")
		b.fieldString("tier", enumOr(toolEventExecTiers, toolEventPlaceholder))
		b.fieldString("approval", enumOr(toolEventExecApprovals, toolEventPlaceholder))
	}
}

func (b *toolEventBuilder) processFields() {
	b.fieldString("action", enumOr(toolEventProcessActions, toolEventPlaceholder))
	b.fieldInt("data_bytes", 0, toolEventMaxInt32)
}

// callFields applies the per-tool allowlist of a call event.
func (b *toolEventBuilder) callFields(tool string) {
	switch tool {
	case "exec":
		b.execFields(true)
	case "process":
		b.processFields()
	case "read", "write", "edit":
		b.fieldString("path", normaliseToolPath)
		b.fieldInt("bytes", 0, toolEventMaxInt32)
	case "apply_patch":
		b.fieldInt("files", 0, toolEventMaxInt32)
	case "web_fetch", "wait_for":
		b.fieldString("url_host", normaliseURLHost)
	case "browser":
		action, _ := b.fieldString("action", enumOr(toolEventBrowserActions, toolEventPlaceholder))
		if action == "open" {
			b.fieldString("url_host", normaliseURLHost)
		}
	}
}

// blankStrings replaces every string value of the event (kind aside) and
// of its fields with "?" (the 2 KiB rule).
func blankStrings(raw rawToolEvent, fields map[string]json.RawMessage) {
	q := json.RawMessage(`"?"`)
	for k, v := range raw {
		if k == "kind" || k == "fields" {
			continue
		}
		if _, st := readString(v); st == numOK {
			raw[k] = q
		}
	}
	for k, v := range fields {
		if _, st := readString(v); st == numOK {
			fields[k] = q
		}
	}
}

// normaliseToolEvent validates and normalises one raw event. ok=false
// means the event is skipped as invalid (ADR-0024 D5 step 5).
func normaliseToolEvent(rawJSON json.RawMessage) (*domain.ToolEvent, bool) {
	var raw rawToolEvent
	if err := json.Unmarshal(rawJSON, &raw); err != nil || raw == nil {
		return nil, false
	}
	b := newToolEventBuilder(raw, len(rawJSON))

	seq, st := readInt(raw["seq"])
	if st != numOK || seq < 0 || seq > toolEventMaxInt32 {
		return nil, false
	}
	kind, _ := readString(raw["kind"])
	e := &domain.ToolEvent{Seq: int(seq), Kind: kind, Origin: domain.ToolEventOriginTask}
	if !b.kindColumns(e, seq) {
		return nil, false
	}
	b.startedAt(e)
	if v, _ := readBool(b.fieldsIn["normalised"]); v || b.normalised {
		b.fieldsOut["normalised"] = true
	}
	fields, err := json.Marshal(b.fieldsOut)
	if err != nil {
		return nil, false
	}
	e.Fields = fields
	return e, true
}

// newToolEventBuilder reads the event's fields object (one that does not
// parse marks the event normalised) and blanks every string of an event
// over toolEventMaxRawBytes (rawLen is its size).
func newToolEventBuilder(raw rawToolEvent, rawLen int) *toolEventBuilder {
	b := &toolEventBuilder{raw: raw, fieldsOut: map[string]any{}}
	if fr, ok := raw["fields"]; ok && string(bytes.TrimSpace(fr)) != "null" {
		if err := json.Unmarshal(fr, &b.fieldsIn); err != nil {
			b.normalised = true
		}
	}
	if rawLen > toolEventMaxRawBytes {
		blankStrings(raw, b.fieldsIn)
		b.normalised = true
	}
	return b
}

// kindColumns applies the per-kind rules. false = invalid: an unknown
// kind, an open whose seq is not 0, another kind at seq 0, a close whose
// last_seq is not seq-1, or an invalid start/call.
func (b *toolEventBuilder) kindColumns(e *domain.ToolEvent, seq int64) bool {
	switch e.Kind {
	case domain.ToolEventOpen:
		if seq != 0 {
			return false
		}
		b.fieldString("runtime_version", func(s string) string {
			if len(s) > toolEventMaxVersion || !toolEventVersionRe.MatchString(s) {
				return toolEventPlaceholder
			}
			return s
		})
	case domain.ToolEventClose:
		if seq == 0 {
			return false
		}
		last, lst := readInt(b.fieldsIn["last_seq"])
		if lst != numOK || last != seq-1 {
			return false
		}
		b.fieldsOut["last_seq"] = last
		b.fieldString("reason", enumOr(toolEventCloseReasons, "error"))
	case domain.ToolEventStart, domain.ToolEventCall:
		return seq != 0 && b.callColumns(e)
	default:
		return false
	}
	return true
}

// startedAt sets started_at from an RFC 3339 time; any other value marks
// the event normalised.
func (b *toolEventBuilder) startedAt(e *domain.ToolEvent) {
	t, st := readString(b.raw["started_at"])
	if st == numMissing {
		return
	}
	if ts, err := time.Parse(time.RFC3339Nano, t); st == numOK && err == nil {
		ts = ts.UTC()
		e.StartedAt = &ts
	} else {
		b.normalised = true
	}
}

// callColumns fills the start/call columns. false = invalid.
func (b *toolEventBuilder) callColumns(e *domain.ToolEvent) bool {
	raw := b.raw
	tool, _ := readString(raw["tool"])
	e.Tool = normaliseToolName(tool)
	if e.Tool != tool {
		b.normalised = true
	}
	callID, _ := readString(raw["call_id"])
	e.CallID = callID
	if !toolEventCallIDRe.MatchString(callID) {
		e.CallID = toolEventPlaceholder
		b.normalised = true
	}
	b.originColumn(e)
	if !b.parentSeqColumn(e) {
		return false
	}
	e.ArgsBytes = b.optInt("args_bytes", toolEventMaxInt32)

	if e.Kind == domain.ToolEventStart {
		switch e.Tool {
		case "exec":
			b.execFields(false)
		case "process":
			b.processFields()
		}
		return true
	}
	return b.resultColumns(e)
}

// originColumn sets a known origin; any other value marks the event
// normalised and keeps the default.
func (b *toolEventBuilder) originColumn(e *domain.ToolEvent) {
	origin, st := readString(b.raw["origin"])
	if st == numMissing {
		return
	}
	switch origin {
	case domain.ToolEventOriginTask, domain.ToolEventOriginTaskSubagent, domain.ToolEventOriginSpawnSubagent:
		e.Origin = origin
	default:
		b.normalised = true
	}
}

// parentSeqColumn sets parent_seq when it is in 1..seq-1. false =
// invalid (above int32); any other value marks the event normalised.
func (b *toolEventBuilder) parentSeqColumn(e *domain.ToolEvent) bool {
	switch p, st := readInt(b.raw["parent_seq"]); {
	case st == numOK && p > toolEventMaxInt32:
		return false
	case st == numOK && p >= 1 && p < int64(e.Seq):
		v := int(p)
		e.ParentSeq = &v
	case st != numMissing:
		b.normalised = true
	}
	return true
}

// resultColumns fills a call's start_seq, duration, result size, ok and
// error class, then its per-tool fields. false = invalid (start_seq not
// below seq).
func (b *toolEventBuilder) resultColumns(e *domain.ToolEvent) bool {
	raw := b.raw
	switch s, st := readInt(raw["start_seq"]); {
	case st == numOK && s >= int64(e.Seq):
		return false
	case st == numOK && s >= 0:
		v := int(s)
		e.StartSeq = &v
	case st != numMissing:
		b.normalised = true
	}
	e.DurationMS = b.optInt("duration_ms", toolEventMaxDuration)
	e.ResultBytes = b.optInt("result_bytes", toolEventMaxInt32)
	if ok, st := readBool(raw["ok"]); st == numOK {
		e.OK = &ok
	} else if st == numBad {
		b.normalised = true
	}
	if ec, st := readString(raw["error_class"]); st != numMissing {
		e.ErrorClass = ec
		if st == numBad || !toolEventErrorClasses[ec] {
			e.ErrorClass = "other"
			b.normalised = true
		}
	}
	b.callFields(e.Tool)
	return true
}

// normaliseToolEvents runs normaliseToolEvent over a batch and counts the
// events skipped as invalid.
func normaliseToolEvents(raw []json.RawMessage) ([]*domain.ToolEvent, int) {
	out := make([]*domain.ToolEvent, 0, len(raw))
	invalid := 0
	for _, r := range raw {
		e, ok := normaliseToolEvent(r)
		if !ok {
			invalid++
			continue
		}
		out = append(out, e)
	}
	return out, invalid
}
