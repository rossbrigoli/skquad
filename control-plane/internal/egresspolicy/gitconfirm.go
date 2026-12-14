package egresspolicy

// push_refs_confirm (ADR-0025 D1): ref globs whose pushes need owner
// approval. Accepted on the git ceiling and in git grant constraints.
//
// The rules are exactly what the gateway's matcher can express
// (tool-gateway/internal/drivers/git/confirmgate.go confirmPatternValid),
// so no stored pattern silently matches nothing. The gateway treats a
// pattern it cannot parse as match-all; validating here keeps that
// fallback for drift, not for data. The control plane does not import
// the gateway module, so the rules are replicated: keep both in sync
// (gitconfirm_test.go reads the gateway's test table to check).

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// ConfirmPatternMaxLen is the longest push_refs_confirm pattern, in
	// bytes (the gateway's confirmPatternMaxLen).
	ConfirmPatternMaxLen = 256
	// ConfirmPatternMaxCount is the most patterns one layer may list.
	ConfirmPatternMaxCount = 32
	// confirmRefForbiddenChars are characters git never allows in a ref
	// name (besides "*", which is the glob): the gateway's
	// refForbiddenChars.
	confirmRefForbiddenChars = "?[\\^~:"
)

// ConfirmPatternProblem returns why pattern is not a valid
// push_refs_confirm glob, or "" when it is valid. A valid pattern starts
// with refs/, has no empty segment, no space or control character, at
// most one "*" per segment, and "**" only as the whole last segment with
// no other "*" in the pattern. It must also obey git's ref name rules:
// no "?", "[", "\", "^", "~", ":", "..", "@{", no segment starting with
// "." or ending with ".lock", and no trailing ".".
func ConfirmPatternProblem(pattern string) string {
	if len(pattern) > ConfirmPatternMaxLen {
		return fmt.Sprintf("must be at most %d bytes", ConfirmPatternMaxLen)
	}
	if !strings.HasPrefix(pattern, "refs/") {
		return confirmPrefixHint(pattern)
	}
	if p := confirmCharProblem(pattern); p != "" {
		return p
	}
	switch {
	case strings.Contains(pattern, ".."):
		return `must not contain ".." (git forbids it in ref names)`
	case strings.Contains(pattern, "@{"):
		return `must not contain "@{" (git forbids it in ref names)`
	case strings.HasSuffix(pattern, "."):
		return `must not end with "." (git forbids it in ref names)`
	}
	segs := strings.Split(pattern, "/")
	for i, s := range segs {
		if p := confirmSegmentProblem(pattern, s, i == len(segs)-1); p != "" {
			return p
		}
	}
	return ""
}

// confirmCharProblem rejects a space, a control character or a
// character git forbids in ref names.
func confirmCharProblem(pattern string) string {
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c <= ' ' || c == 0x7f {
			return "must not contain spaces or control characters"
		}
		if strings.IndexByte(confirmRefForbiddenChars, c) >= 0 {
			return fmt.Sprintf("must not contain %q (git forbids it in ref names; only * is a glob)", string(c))
		}
	}
	return ""
}

// confirmSegmentProblem checks one '/'-segment s of pattern; last is
// true for the final segment.
func confirmSegmentProblem(pattern, s string, last bool) string {
	switch {
	case s == "":
		return "must not have an empty path segment"
	case strings.HasPrefix(s, "."):
		return `no segment may start with "." (git forbids it in ref names)`
	case strings.HasSuffix(s, ".lock"):
		return `no segment may end with ".lock" (git forbids it in ref names)`
	case strings.Contains(s, "**"):
		if s != "**" || !last {
			return `"**" is only allowed as the whole last segment (for example refs/heads/release/**)`
		}
		if strings.Count(pattern, "*") != 2 {
			return `a pattern ending in "**" must not contain another "*"`
		}
	case strings.Count(s, "*") > 1:
		return `at most one "*" per segment`
	}
	return ""
}

// ConfirmPatternValid reports whether pattern is a valid
// push_refs_confirm glob (the gateway's confirmPatternValid).
func ConfirmPatternValid(pattern string) bool {
	return ConfirmPatternProblem(pattern) == ""
}

// confirmPrefixHint is the message for a pattern outside refs/. A bare
// branch name gets the full ref spelled out, so "main" suggests
// refs/heads/main.
func confirmPrefixHint(pattern string) string {
	p := strings.TrimSpace(pattern)
	if p == "" || strings.ContainsAny(p, " \t") || strings.HasPrefix(p, "/") {
		return "must start with refs/ (for example refs/heads/main)"
	}
	if strings.HasPrefix(p, "heads/") || strings.HasPrefix(p, "tags/") {
		return "must start with refs/ (did you mean refs/" + p + "?)"
	}
	return "must start with refs/ (did you mean refs/heads/" + p + "?)"
}

// validateConfirmList validates the push_refs_confirm key of a git
// ceiling or grant constraints object (field is its display path).
// Absent or null is fine (no gate); [] is fine (no gate). Otherwise it
// must be a list of at most ConfirmPatternMaxCount valid patterns.
func validateConfirmList(obj map[string]json.RawMessage, field string) Violations {
	raw, ok := obj["push_refs_confirm"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return Violations{{Field: field, Code: "invalid_type", Message: field + " must be an array of strings"}}
	}
	if len(list) > ConfirmPatternMaxCount {
		return Violations{{Field: field, Code: "invalid_value", Message: fmt.Sprintf("%s must list at most %d patterns", field, ConfirmPatternMaxCount)}}
	}
	var v Violations
	for i, p := range list {
		if problem := ConfirmPatternProblem(p); problem != "" {
			v = append(v, Violation{
				Field:   fmt.Sprintf("%s[%d]", field, i),
				Code:    "invalid_value",
				Message: fmt.Sprintf("push_refs_confirm pattern %q %s", p, problem),
			})
		}
	}
	return v
}

// confirmListKept enforces the sticky union on a grant (ADR-0025 D1).
// The gateway gates on ceiling ∪ grant, so a grant cannot drop a
// ceiling pattern; when a grant sets its own list anyway, that list
// must still cover every ceiling pattern (the denyGrows rule), so that
// what the grant says is what is enforced. Added patterns are
// narrowing and always allowed. Coverage is the confirm grammar's
// (confirmCovers), not the generic glob subset.
func confirmListKept(cList, ceList []string) Violations {
	var v Violations
	for _, ce := range ceList {
		covered := false
		for _, c := range cList {
			if confirmCovers(c, ce) {
				covered = true
				break
			}
		}
		if !covered {
			v = append(v, Violation{
				Field:   "constraints.push_refs_confirm",
				Code:    "confirm_dropped",
				Message: "grant does not list " + ce + ", which the resource ceiling gates (a grant may add confirm patterns, never drop the ceiling's)",
			})
		}
	}
	return v
}

// confirmCovers reports whether every ref the valid push_refs_confirm
// pattern ce matches is also matched by the valid pattern c. A pattern
// ending in "/**" matches refs of any depth under its prefix, which no
// pattern of single-segment "*" covers: it is covered only by itself or
// by a "/**" pattern whose prefix is a prefix of its own. Any other
// pattern has a fixed depth, so the generic glob cover applies.
func confirmCovers(c, ce string) bool {
	if c == ce {
		return true
	}
	if strings.HasSuffix(ce, "/**") {
		return strings.HasSuffix(c, "/**") && strings.HasPrefix(strings.TrimSuffix(ce, "**"), strings.TrimSuffix(c, "**"))
	}
	return globCovers(c, ce)
}
