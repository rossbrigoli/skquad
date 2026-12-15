package domain

// ADR-0028 D3: the owner's approval for an exec command at tier high.
//
// A confirmation is bound to one argv (args_hash over its JSON). An
// "approve this and future" decision becomes a standing grant whose tool
// string carries its scope:
//
//   - exact  "exec=<quoted argv>": that argv only (the default);
//   - family "exec*<quoted argv0> <quoted argv1> *": argv0 and its first
//     argument with any further arguments, chosen by the owner, offered
//     only for an argv of two or more words. There is no argv0-only scope.
//
// Words are quoted as POSIX shell words (ShellQuote, the rules of Python's
// shlex.quote), so an exact argv whose last word is a literal "*" is
// written '*' and never reads as a family.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on an argv sent for approval.
const (
	MaxExecConfirmArgs      = 64
	MaxExecConfirmArgBytes  = 1024
	MaxExecConfirmArgvBytes = 4096
	MaxExecProgramBytes     = 1024
)

// Exec confirmation tool identities.
const (
	// ExecConfirmToolPrefix starts a confirmation row's tool:
	// "exec#<basename of argv0>".
	ExecConfirmToolPrefix = "exec#"
	// ExecStandingExactPrefix and ExecStandingFamilyPrefix start a
	// standing grant's tool.
	ExecStandingExactPrefix  = "exec="
	ExecStandingFamilyPrefix = "exec*"
)

// Standing grant scopes the owner may choose.
const (
	ExecScopeExact  = "exact"
	ExecScopeFamily = "family"
)

// execPrintable reports whether s is valid UTF-8 made only of printable
// characters and plain spaces. The owner reads these words in the Inbox
// and the chat, so newlines, other control characters (C0, C1), format
// characters such as bidi overrides and zero-width marks, and line or
// paragraph separators are refused: the control plane does not trust the
// runtime to have filtered them (Sherlock's review, flag A).
func execPrintable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// ValidateExecProgram checks the resolved program path the runtime sends
// with an argv: absolute, at most MaxExecProgramBytes, printable.
func ValidateExecProgram(program string) error {
	switch {
	case !strings.HasPrefix(program, "/"):
		return errors.New("program must be an absolute path")
	case len(program) > MaxExecProgramBytes:
		return fmt.Errorf("program is longer than %d bytes", MaxExecProgramBytes)
	case !execPrintable(program):
		return errors.New("program contains control, format or non-UTF-8 characters")
	}
	return nil
}

// ValidateExecArgv checks an argv sent for approval.
func ValidateExecArgv(argv []string) error {
	if len(argv) == 0 {
		return errors.New("argv must hold at least the program")
	}
	if len(argv) > MaxExecConfirmArgs {
		return fmt.Errorf("argv may hold at most %d words", MaxExecConfirmArgs)
	}
	total := 0
	for i, word := range argv {
		if !execPrintable(word) {
			return fmt.Errorf("argv word %d contains control, format or non-UTF-8 characters", i)
		}
		if len(word) > MaxExecConfirmArgBytes {
			return fmt.Errorf("argv word %d is longer than %d bytes", i, MaxExecConfirmArgBytes)
		}
		total += len(word) + 1
	}
	if strings.TrimSpace(argv[0]) == "" {
		return errors.New("argv must start with a program")
	}
	if total > MaxExecConfirmArgvBytes {
		return fmt.Errorf("argv is longer than %d bytes", MaxExecConfirmArgvBytes)
	}
	return nil
}

// ExecArgsHash is the hash a confirmation is bound to: sha256 hex over
// the argv's JSON array.
func ExecArgsHash(argv []string) string {
	body, _ := json.Marshal(argv)
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// ExecConfirmTool is the confirmation row's tool: "exec#" + the program's
// base name.
func ExecConfirmTool(argv []string) string {
	if len(argv) == 0 {
		return ExecConfirmToolPrefix
	}
	return ExecConfirmToolPrefix + path.Base(argv[0])
}

// ShellQuote quotes one word for a POSIX shell, as Python's shlex.quote:
// a word of only safe characters is left as it is, anything else is put
// in single quotes.
func ShellQuote(word string) string {
	if word == "" {
		return "''"
	}
	safe := true
	for _, r := range word {
		if !shellSafeRune(r) {
			safe = false
			break
		}
	}
	if safe {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'"'"'`) + "'"
}

func shellSafeRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("_@%+=:,./-", r)
}

// ShellJoin quotes and joins argv, as Python's shlex.join.
func ShellJoin(argv []string) string {
	out := make([]string, len(argv))
	for i, w := range argv {
		out[i] = ShellQuote(w)
	}
	return strings.Join(out, " ")
}

// ExecStandingTool is the standing grant tool for argv under scope, and
// false when the scope is unknown or not offered for this argv.
func ExecStandingTool(argv []string, scope string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	switch scope {
	case ExecScopeExact, "":
		return ExecStandingExactPrefix + ShellJoin(argv), true
	case ExecScopeFamily:
		if len(argv) < 2 {
			return "", false
		}
		return ExecStandingFamilyPrefix + ShellJoin(argv[:2]) + " *", true
	}
	return "", false
}

// ExecStandingTools lists the standing grant tools that cover argv, most
// specific first: the exact scope, then the family (when it has one).
func ExecStandingTools(argv []string) []string {
	var out []string
	for _, scope := range []string{ExecScopeExact, ExecScopeFamily} {
		if tool, ok := ExecStandingTool(argv, scope); ok {
			out = append(out, tool)
		}
	}
	return out
}
