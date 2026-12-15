package domain

// S-457 (ADR-0028): risk tiers and a command allowlist for the exec
// built-in.
//
// An agent's exec settings are a tier (low, medium, high) and a list of
// allowed commands. low is today's behaviour (any command the platform
// denylist does not catch). medium runs only allowed commands and refuses
// the rest. high runs allowed commands and asks the owner for anything
// else. The platform admin may set a floor (the exec policy's minTier);
// the effective tier is the higher of the two.
//
// The control plane stores and validates; the runtime enforces (ADR-0028
// D4). An allowed command is a sequence of plain words. Matching
// (ExecCommandMatches, the reference the runtime mirrors):
//
//   - without a trailing "*", the argv must equal the words exactly:
//     "go test" matches `go test` only;
//   - with a trailing "*", the argv must start with the words before it,
//     followed by zero or more further arguments: "go test *" matches
//     `go test` and `go test ./...`.
//
// The runtime compares the first word after resolving both sides on its
// trusted PATH (ADR-0028 D2); ExecCommandMatches compares words as given.
// Entries never contain shell syntax: the runtime runs allowed commands
// without a shell, so what was matched is what runs.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Exec tiers, lowest to highest.
const (
	ExecTierLow    = "low"
	ExecTierMedium = "medium"
	ExecTierHigh   = "high"
)

// ExecTiers lists the tiers in rank order.
var ExecTiers = []string{ExecTierLow, ExecTierMedium, ExecTierHigh}

// Limits on an allowlist. They keep the runtime's per-call matching cheap
// and the owner's list reviewable.
const (
	MaxExecAllowedCommands   = 100
	MaxExecAllowedCommandLen = 256
)

// ExecSettings is one agent's exec tier and allowlist.
type ExecSettings struct {
	Tier            string   `json:"tier"`
	AllowedCommands []string `json:"allowed_commands"`
}

// DefaultExecSettings is what an agent with no stored settings has:
// today's behaviour.
func DefaultExecSettings() ExecSettings {
	return ExecSettings{Tier: ExecTierLow, AllowedCommands: []string{}}
}

// IsExecTier reports whether tier is a known tier.
func IsExecTier(tier string) bool {
	return slices.Contains(ExecTiers, tier)
}

// execTierRank orders tiers; an unknown tier ranks as low.
func execTierRank(tier string) int {
	if i := slices.Index(ExecTiers, tier); i >= 0 {
		return i
	}
	return 0
}

// ExecTierBelow reports whether tier is lower than floor. An empty floor
// (no platform minimum) is never above anything.
func ExecTierBelow(tier, floor string) bool {
	return floor != "" && execTierRank(tier) < execTierRank(floor)
}

// EffectiveExecTier is the tier the runtime enforces: the agent's tier,
// raised to the platform floor when the floor is higher.
func EffectiveExecTier(tier, floor string) string {
	if !IsExecTier(tier) {
		tier = ExecTierLow
	}
	if IsExecTier(floor) && ExecTierBelow(tier, floor) {
		return floor
	}
	return tier
}

// execWordRe is one word of an allowed command: no shell syntax, quotes,
// expansions or globs. "*" is handled separately (last word only).
var execWordRe = regexp.MustCompile(`^[A-Za-z0-9_./:=,@%+-]+$`)

// execProgramRe is the first word: a bare program name, or an absolute
// path. Relative paths (./git, bin/git) are refused: the runtime resolves
// bare names on its own trusted PATH (ADR-0028 D2).
var execProgramRe = regexp.MustCompile(`^(/[A-Za-z0-9_.+-]+)+$|^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)

// execInterpreters run code taken from their arguments. Allowing one lets
// the agent run anything, so the API warns (ADR-0028 D2). Not exhaustive.
var execInterpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"python": true, "python3": true, "node": true, "deno": true, "bun": true,
	"perl": true, "ruby": true, "php": true, "lua": true, "Rscript": true,
	"env": true, "xargs": true, "npx": true, "awk": true,
	"find": true, "sudo": true, "eval": true, "exec": true,
}

// execWorkspaceRunners run code from files in the workspace (build
// scripts, package.json scripts, tests, Makefiles), which the agent can
// write. Allowing one lets the agent run anything it writes first, so the
// API warns. Not exhaustive.
var execWorkspaceRunners = map[string]bool{
	"make": true, "npm": true, "yarn": true, "pnpm": true, "mvn": true, "gradle": true,
	"go": true, "cargo": true, "pytest": true, "tox": true, "rake": true, "bundle": true,
}

// CanonicalExecCommand collapses whitespace in an allowed command.
func CanonicalExecCommand(cmd string) string {
	return strings.Join(strings.Fields(cmd), " ")
}

// CanonicalExecSettings returns s with each command canonicalised,
// duplicates and empty entries dropped (first occurrence kept), and an
// unknown or empty tier read as low. Reads use it so a stored row from
// another release never breaks a read.
func CanonicalExecSettings(s ExecSettings) ExecSettings {
	out := ExecSettings{Tier: s.Tier, AllowedCommands: []string{}}
	if !IsExecTier(out.Tier) {
		out.Tier = ExecTierLow
	}
	for _, c := range s.AllowedCommands {
		c = CanonicalExecCommand(c)
		if c != "" && !slices.Contains(out.AllowedCommands, c) {
			out.AllowedCommands = append(out.AllowedCommands, c)
		}
	}
	return out
}

// ValidateExecSettings checks settings an owner submits. It returns
// field-level errors (the write is refused) and warnings (the write
// proceeds; the API passes them on). s should be canonical.
func ValidateExecSettings(s ExecSettings) (errs, warnings []string) {
	if !IsExecTier(s.Tier) {
		errs = append(errs, "tier must be one of: low, medium, high")
	}
	if len(s.AllowedCommands) > MaxExecAllowedCommands {
		errs = append(errs, fmt.Sprintf("allowed_commands may hold at most %d entries", MaxExecAllowedCommands))
	}
	for _, c := range s.AllowedCommands {
		e, w := validateExecCommand(c)
		errs = append(errs, e...)
		warnings = append(warnings, w...)
	}
	switch {
	case s.Tier == ExecTierMedium && len(s.AllowedCommands) == 0:
		warnings = append(warnings, "allowed_commands is empty: at tier medium every command is refused")
	case s.Tier == ExecTierHigh && len(s.AllowedCommands) == 0:
		warnings = append(warnings, "allowed_commands is empty: at tier high every command needs the owner's approval")
	}
	if s.Tier == ExecTierLow && len(s.AllowedCommands) > 0 {
		warnings = append(warnings, "allowed_commands has no effect at tier low: every command not denied by the platform runs")
	}
	return errs, warnings
}

// validateExecCommand checks one canonical allowed command.
func validateExecCommand(c string) (errs, warnings []string) {
	if len(c) > MaxExecAllowedCommandLen {
		return []string{fmt.Sprintf("allowed command %q is longer than %d characters", truncateForMessage(c), MaxExecAllowedCommandLen)}, nil
	}
	words := strings.Fields(c)
	if len(words) == 0 {
		return []string{"allowed commands may not be empty"}, nil
	}
	if !execProgramRe.MatchString(words[0]) {
		return []string{fmt.Sprintf("allowed command %q must start with a program name or an absolute path (no relative paths, no wildcard)", c)}, nil
	}
	for i, word := range words[1:] {
		if word == "*" {
			if i != len(words)-2 {
				return []string{fmt.Sprintf("allowed command %q: \"*\" may only be the last word", c)}, nil
			}
			continue
		}
		if !execWordRe.MatchString(word) {
			return []string{fmt.Sprintf("allowed command %q contains shell syntax, quotes or a wildcard inside a word; list plain words, with \"*\" alone as the last word", c)}, nil
		}
	}
	program := path.Base(words[0])
	switch {
	case execInterpreters[program]:
		warnings = append(warnings, fmt.Sprintf("allowed command %q runs code from its arguments: it lets the agent run anything", c))
	case execWorkspaceRunners[program]:
		warnings = append(warnings, fmt.Sprintf("allowed command %q runs code from files in the workspace, which the agent can write: it lets the agent run anything it writes first", c))
	case len(words) == 2 && words[1] == "*":
		warnings = append(warnings, fmt.Sprintf("allowed command %q allows any arguments: options such as git's -c can run other programs", c))
	}
	return nil, warnings
}

func truncateForMessage(s string) string {
	const max = 40
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

// ExecCommandMatches reports whether argv is allowed by one canonical
// allowed command (see the package comment for the rules).
func ExecCommandMatches(entry string, argv []string) bool {
	words := strings.Fields(entry)
	if len(words) == 0 {
		return false
	}
	if words[len(words)-1] == "*" {
		prefix := words[:len(words)-1]
		return len(argv) >= len(prefix) && slices.Equal(argv[:len(prefix)], prefix)
	}
	return slices.Equal(argv, words)
}

// ExecSettingsETag is the version tag of an agent's canonical exec
// settings: sha256 hex over their JSON. Both stores use it for the
// If-Match compare-and-set and the handler for the ETag.
func ExecSettingsETag(s ExecSettings) string {
	body, _ := json.Marshal(CanonicalExecSettings(s))
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
