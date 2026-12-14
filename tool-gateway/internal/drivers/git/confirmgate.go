package git

// Owner approval gate for pushes to protected refs (ADR-0025).
//
// A git policy may list ref globs in push_refs_confirm. A
// git-receive-pack POST touching a matching ref is held until the owner
// approves it through the TG-8 confirmation flow, the same way the ssh
// driver gates deny-pattern commands:
//
//	tool     = "git_push#<repo>#<sorted unique matched patterns joined by |>"
//	argsHash = ArgsHash(resource, "git_push",
//	             {agent_id, repo, commands: [{ref, old, new}] sorted by ref,
//	              push_options (only when sent, in order)})
//
// so approve-once releases exactly these SHAs on exactly these refs, with
// exactly these push options, for this agent, and a standing approval
// covers one repo and one pattern set. The gate runs after the command
// section is parsed and before rate limiting, credential resolution and
// any upstream connection: a held push never reaches the forge and never
// fetches the token.
//
// Scope is the upstream (host, repo), not the resource id: the pattern
// list is the union over every git grant the agent holds that reaches the
// same repo, so a second, ungated resource for the repo cannot be used to
// skip the gate while the agent also holds a live grant on the gated one.
// The agent's grants alone do not cover an agent granted only an ungated
// resource for the repo, so the union also takes every git_gated_repos
// entry of the snapshot (the gates of all git resources, granted or not)
// that reaches the same repo. Until the control plane sends that list,
// every git resource for a gated repo must carry the key. Every
// unreadable input widens the gate, never narrows it.
//
// Known limit: the gate matches the ref names in the command list, but
// receive-pack updates through upstream symbolic refs, and the v0
// advertisement does not say where a symref points. A push to an alias
// (refs/heads/master pointing at refs/heads/main) moves the target
// without matching its pattern, so patterns must cover every upstream
// alias of a gated ref.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// ConfirmationClient is the TG-8 confirmation surface the push gate needs.
type ConfirmationClient interface {
	CheckWithDisplay(ctx context.Context, resourceID, agentID, tool, argsHash, display string) (*confirmation.CheckResult, error)
	Consume(ctx context.Context, id, argsHash string) (*confirmation.ConsumeResult, error)
}

// confirmationHeader is the retry header an agent sends after approval
// (the gateway route passes it to the driver as Request.ConfirmationID).
const confirmationHeader = "X-Skquad-Confirmation-Id"

const (
	// confirmPatternMaxLen matches the control plane's pattern limit.
	confirmPatternMaxLen = 256
	// unparseableConfirm stands for a push_refs_confirm value the gateway
	// cannot read. It is not a valid pattern, so it matches every ref.
	unparseableConfirm = "(unparseable)"
	// displayMaxBytes matches the control plane's display column cap.
	displayMaxBytes = 2048
	// displayMaxOptions and displayOptionsMaxBytes bound the push
	// options a gated push may carry: the owner must see all of them in
	// full, so a push over either bound is refused, not truncated.
	displayMaxOptions      = 32
	displayOptionsMaxBytes = 1024
	// retryRefspecMax bounds the refspecs spelled out in the retry hint,
	// and retryHintMaxLen their length (a side-band line holds 1000).
	retryRefspecMax = 8
	retryHintMaxLen = 880
	// refForbiddenChars are characters git never allows in a ref name
	// (besides "*", which is the glob).
	refForbiddenChars = "?[\\^~:"
)

// Gate outcomes recorded on the git_push audit event (ADR-0025 D7).
const (
	gateNone         = "none"
	gatePending      = "pending"
	gateApprovedOnce = "approved_once"
	gateStanding     = "standing"
	gateDenied       = "denied"
	gateUnavailable  = "unavailable"
)

// ── policy: parsing, union, matching ─────────────────────────────────────

// parseConfirmList reads one layer's push_refs_confirm. Unset or null is
// nil. A value that is not a list of strings, and an empty entry, become
// unparseableConfirm (match-all): an unreadable gate must not open.
func parseConfirmList(raw json.RawMessage) []string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil
	}
	var list []string
	if err := json.Unmarshal(t, &list); err != nil {
		return []string{unparseableConfirm}
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		v = strings.TrimSpace(v)
		if v == "" {
			v = unparseableConfirm
		}
		out = append(out, v)
	}
	return out
}

// unionConfirm folds layers of push_refs_confirm into one list without
// duplicates, in first-seen order. nil when no layer sets a pattern.
func unionConfirm(layers ...json.RawMessage) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range layers {
		for _, p := range parseConfirmList(raw) {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// confirmPatternValid reports whether the gateway matcher can express
// pattern exactly: it starts with refs/, has no empty segment, no space
// or control character, at most one "*" per segment, and "**" only as
// the whole last segment with no other "*" in the pattern (globMatch
// reads anything before a trailing "**" literally). Apart from "*", the
// pattern must also obey git's ref name rules (git check-ref-format):
// "?", "[", "\", "^", "~", ":", "..", "@{", a segment starting with
// "." or ending with ".lock", and a trailing "." never occur in a ref,
// so a pattern holding one (a shell-style "refs/tags/v?.*", say) would
// silently match nothing. Such a pattern is not valid, so it matches
// every ref.
func confirmPatternValid(pattern string) bool {
	if len(pattern) > confirmPatternMaxLen || !strings.HasPrefix(pattern, "refs/") {
		return false
	}
	for i := 0; i < len(pattern); i++ {
		if c := pattern[i]; c <= ' ' || c == 0x7f || strings.IndexByte(refForbiddenChars, c) >= 0 {
			return false
		}
	}
	if strings.Contains(pattern, "..") || strings.Contains(pattern, "@{") || strings.HasSuffix(pattern, ".") {
		return false
	}
	segs := strings.Split(pattern, "/")
	for i, s := range segs {
		switch {
		case s == "", strings.HasPrefix(s, "."), strings.HasSuffix(s, ".lock"):
			return false
		case strings.Contains(s, "**"):
			if s != "**" || i != len(segs)-1 || strings.Count(pattern, "*") != 2 {
				return false
			}
		case strings.Count(s, "*") > 1:
			return false
		}
	}
	return true
}

// confirmMatch reports whether ref needs approval under pattern. A
// pattern the gateway cannot parse matches every ref (ADR-0025 D1).
func confirmMatch(pattern, ref string) bool {
	return !confirmPatternValid(pattern) || globMatch(pattern, ref)
}

// matchConfirm returns, per command, the patterns it matches (nil when
// it is not gated), and the sorted unique set of all matched patterns.
func matchConfirm(patterns []string, cmds []pushCommand) ([][]string, []string) {
	perCmd := make([][]string, len(cmds))
	set := map[string]bool{}
	for i, c := range cmds {
		for _, p := range patterns {
			if confirmMatch(p, c.Ref) {
				perCmd[i] = append(perCmd[i], p)
				set[p] = true
			}
		}
	}
	matched := make([]string, 0, len(set))
	for p := range set {
		matched = append(matched, p)
	}
	sort.Strings(matched)
	return perCmd, matched
}

// ── scope: (host, repo) across the agent's git grants ────────────────────

// repoKey identifies an upstream location: a lowercased host with the
// port in canonical decimal and without a default port, and lowercased
// path segments with "." and ".." resolved and without ".git" suffixes.
// The normalisation only ever makes two spellings equal, never apart, so
// it can add gates but not remove them. Path case is folded because the
// common forges treat org and repo names case-insensitively; dot
// segments are resolved because the request path keeps them literally
// and forges and their front proxies commonly resolve them (RFC 3986).
type repoKey struct {
	host string
	segs []string
}

// parseBaseURL is the repoKey of a git resource's base_url.
func parseBaseURL(baseURL string) (repoKey, bool) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return repoKey{}, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return repoKey{}, false
	}
	if port := u.Port(); port != "" {
		// "0443" dials port 443: compare ports as numbers.
		n, err := strconv.Atoi(port)
		if err != nil {
			return repoKey{}, false
		}
		if n != 80 && n != 443 {
			host += ":" + strconv.Itoa(n)
		}
	}
	return repoKey{host: host, segs: normSegments(u.Path)}, true
}

// upstreamRepo is the repoKey of repo served under baseURL.
func upstreamRepo(baseURL, repo string) (repoKey, bool) {
	k, ok := parseBaseURL(baseURL)
	if !ok {
		return repoKey{}, false
	}
	k.segs = append(k.segs, normSegments(repo)...)
	return k, true
}

// normSegments splits a path or repo glob into normalised segments,
// resolving "." and ".." the way RFC 3986 remove_dot_segments does (a
// ".." above the root is dropped).
func normSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		s = strings.ToLower(s)
		switch s {
		case "", ".":
			continue
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			continue
		}
		if s = strings.TrimSuffix(s, ".git"); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// relativeTo is the repo path of k under base, when base is a proper
// prefix of k on the same host.
func (k repoKey) relativeTo(base repoKey) (string, bool) {
	if k.host != base.host || len(base.segs) >= len(k.segs) {
		return "", false
	}
	for i, s := range base.segs {
		if k.segs[i] != s {
			return "", false
		}
	}
	return strings.Join(k.segs[len(base.segs):], "/"), true
}

// scopedConfirmPatterns is the push_refs_confirm list for a push of repo
// through grant cur: cur's own (ceiling ∪ grant) plus that of every other
// git grant in snap, and of every git_gated_repos entry in snap, that
// reaches the same upstream repo (ADR-0025 D2).
func scopedConfirmPatterns(cur *policy.Grant, curPol *Policy, snap *policy.Snapshot, repo string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(ps []string) {
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	add(curPol.PushRefsConfirm)
	if snap == nil {
		return out
	}
	key, ok := upstreamRepo(curPol.BaseURL, repo)
	if !ok {
		return out
	}
	for i := range snap.Grants {
		g := &snap.Grants[i]
		if g.ResourceType != "git" || (cur != nil && g.ResourceID == cur.ResourceID) {
			continue
		}
		add(grantConfirmFor(g, key))
	}
	add(gatedReposConfirmFor(snap.GitGatedRepos, key))
	return out
}

// placedConfirm applies the placement rules shared by other grants and
// git_gated_repos entries. base is the source's base_url (placed is
// false when it cannot be read), readable whether its repo list and
// patterns could be read, covers whether that repo list covers a repo
// path relative to base, and patterns its push_refs_confirm. A source
// that cannot be placed gates everything when it may be gated (its
// gate may be meant for this repo); one placed under the repo's host
// and path gates everything when it cannot be read.
func placedConfirm(key, base repoKey, placed, readable bool, covers func(rel string) bool, patterns []string) []string {
	if !placed {
		if !readable || len(patterns) > 0 {
			return []string{unparseableConfirm}
		}
		return nil
	}
	rel, ok := key.relativeTo(base)
	if !ok {
		return nil
	}
	if !readable {
		return []string{unparseableConfirm}
	}
	if !covers(rel) {
		return nil
	}
	return patterns
}

// grantConfirmFor is another git grant's push_refs_confirm when that
// grant reaches the upstream repo key: same host, base path a prefix of
// the repo path, and a repos_allow (ceiling or grant) covering the rest.
// A grant whose policy cannot be read but whose base_url points at the
// repo's host gates everything. So does a gated grant that cannot be
// placed because its config or base_url cannot be read: its gate may be
// meant for this repo.
func grantConfirmFor(g *policy.Grant, key repoKey) []string {
	var ce, con gitPolicyShape
	policyOK := parseObject(g.Ceiling, &ce) == nil && parseObject(g.Constraints, &con) == nil
	var cfg gitConfigShape
	base, placed := repoKey{}, parseObject(g.Config, &cfg) == nil
	if placed {
		base, placed = parseBaseURL(cfg.BaseURL)
	}
	covers := func(rel string) bool { return reposCover(ce.ReposAllow, rel) || reposCover(con.ReposAllow, rel) }
	return placedConfirm(key, base, placed, policyOK, covers, unionConfirm(ce.PushRefsConfirm, con.PushRefsConfirm))
}

// gatedRepoShape is one entry of the snapshot's git_gated_repos: a git
// resource's base_url, the repo globs it serves (repos_allow syntax,
// relative to base_url) and its push_refs_confirm.
type gatedRepoShape struct {
	BaseURL         string          `json:"base_url"`
	Repos           json.RawMessage `json:"repos"`
	PushRefsConfirm json.RawMessage `json:"push_refs_confirm"`
}

// gatedReposConfirmFor is the union of push_refs_confirm over the
// git_gated_repos entries that reach the upstream repo key, with the
// same normalisation and placement rules as other grants. Absent, null
// or [] adds nothing. A value that is not a list, and an entry that is
// not an object with a string base_url, cannot be placed and gate
// everything. An entry whose repos is missing, not a list of strings or
// holds an empty glob gates everything when its base_url reaches the
// repo (or cannot be read).
func gatedReposConfirmFor(raw json.RawMessage, key repoKey) []string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(t, &entries); err != nil {
		return []string{unparseableConfirm}
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		var ent gatedRepoShape
		if err := json.Unmarshal(e, &ent); err != nil || bytes.Equal(bytes.TrimSpace(e), []byte("null")) {
			return []string{unparseableConfirm}
		}
		repos, reposOK := parseGatedRepos(ent.Repos)
		base, placed := parseBaseURL(ent.BaseURL)
		covers := func(rel string) bool { return reposCover(&repos, rel) }
		for _, p := range placedConfirm(key, base, placed, reposOK, covers, parseConfirmList(ent.PushRefsConfirm)) {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// parseGatedRepos reads an entry's repos: a list of non-empty strings.
// Anything else is unreadable (false).
func parseGatedRepos(raw json.RawMessage) ([]string, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil, false
	}
	var list []string
	if err := json.Unmarshal(t, &list); err != nil {
		return nil, false
	}
	for _, r := range list {
		if strings.TrimSpace(r) == "" {
			return nil, false
		}
	}
	return list, true
}

// reposCover reports whether a repos_allow list covers the normalised
// repo path rel, with the globs normalised the same way.
func reposCover(list *[]string, rel string) bool {
	if list == nil {
		return false
	}
	for _, p := range *list {
		if globMatch(strings.Join(normSegments(strings.TrimSpace(p)), "/"), rel) {
			return true
		}
	}
	return false
}

// ── identity, hash, display ──────────────────────────────────────────────

// commandKind classifies a command: create (old all zeros), delete (new
// all zeros) or update. Fast-forward and force are not told apart.
func commandKind(c pushCommand) string {
	switch {
	case strings.Trim(c.Old, "0") == "":
		return "create"
	case strings.Trim(c.New, "0") == "":
		return "delete"
	default:
		return "update"
	}
}

// sortedCommands is cmds sorted by ref (then ids, for determinism).
func sortedCommands(cmds []pushCommand) []pushCommand {
	out := append([]pushCommand(nil), cmds...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Ref != out[j].Ref {
			return out[i].Ref < out[j].Ref
		}
		if out[i].Old != out[j].Old {
			return out[i].Old < out[j].Old
		}
		return out[i].New < out[j].New
	})
	return out
}

// classifyCommands is the audit form of cmds, sorted by ref.
func classifyCommands(cmds []pushCommand) []drivers.PushCommand {
	out := make([]drivers.PushCommand, 0, len(cmds))
	for _, c := range sortedCommands(cmds) {
		out = append(out, drivers.PushCommand{Ref: c.Ref, Old: c.Old, New: c.New, Kind: commandKind(c)})
	}
	return out
}

// pushToolIdentity is the confirmation tool name for a gated push.
func pushToolIdentity(repo string, matched []string) string {
	return "git_push#" + repo + "#" + strings.Join(matched, "|")
}

// pushArgsHash binds an approval to the resource, the agent, the repo,
// the exact command list (every ref and both ids) and the push options
// in the order sent (a forge may act on them, for example to start a
// pipeline with variables). A push without options hashes as it did
// before options were bound.
func pushArgsHash(resourceID, agentID, repo string, cmds []pushCommand, options []string) (string, error) {
	type command struct {
		Ref string `json:"ref"`
		Old string `json:"old"`
		New string `json:"new"`
	}
	canonical := struct {
		AgentID  string    `json:"agent_id"`
		Repo     string    `json:"repo"`
		Commands []command `json:"commands"`
		Options  []string  `json:"push_options,omitempty"`
	}{AgentID: agentID, Repo: repo, Commands: []command{}, Options: options}
	for _, c := range sortedCommands(cmds) {
		canonical.Commands = append(canonical.Commands, command{Ref: c.Ref, Old: c.Old, New: c.New})
	}
	b, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	return confirmation.ArgsHash(resourceID, "git_push", b), nil
}

// pushDisplay is the owner-facing summary sent with the confirmation,
// built from the parsed commands only and capped at displayMaxBytes.
// The push order is the agent's to choose, so the display does not
// follow it: first one line per matched pattern with counts by kind
// (exact patterns first), then one line per gated ref, riskiest first
// (refs under an exact pattern, then deletes, updates, creates), then a
// count of the rest. A truncated tail hides the least risky refs first,
// and a matched pattern only when the pattern lines alone pass the cap.
//
// Push options, when sent, follow the pattern lines, one per line and
// Go-quoted (ASCII only) so every byte the approval binds is visible
// and unambiguous. The forge may act on them, so they are never cut: ok
// is false when they cannot all be shown in full (more than
// displayMaxOptions options, or more than displayOptionsMaxBytes of
// option lines, or a display that would pass the cap), and the gate
// then refuses the push rather than ask for an approval the owner
// cannot read.
func pushDisplay(repo, resourceID string, cmds []pushCommand, perCmd [][]string, options []string, notes ...string) (string, bool) {
	optLines, ok := optionLines(options)
	if !ok {
		return "", false
	}
	refs, counts := gatedCommands(cmds, perCmd)
	// S-425: alias notes follow the pattern lines.
	head := append(patternLines(repo, resourceID, counts), notes...)
	out := renderDisplay(head, optLines, refs, len(cmds)-len(refs))
	if len(optLines) > 0 && len(out) > displayMaxBytes {
		return "", false
	}
	return out, true
}

// gatedRef is one gated command for the display; exact is true when an
// exact (wildcard-free) pattern matched it.
type gatedRef struct {
	c     pushCommand
	exact bool
}

// gatedCommands returns the gated commands, riskiest first (exact
// pattern, then deletes, updates, creates, then by ref), and the count
// of commands of each kind per matched pattern.
func gatedCommands(cmds []pushCommand, perCmd [][]string) ([]gatedRef, map[string]map[string]int) {
	var refs []gatedRef
	counts := map[string]map[string]int{}
	for i, c := range cmds {
		if len(perCmd[i]) == 0 {
			continue
		}
		g := gatedRef{c: c}
		for _, p := range perCmd[i] {
			g.exact = g.exact || isExactPattern(p)
			if counts[p] == nil {
				counts[p] = map[string]int{}
			}
			counts[p][commandKind(c)]++
		}
		refs = append(refs, g)
	}
	sort.SliceStable(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.exact != b.exact {
			return a.exact
		}
		if ka, kb := kindRisk(a.c), kindRisk(b.c); ka != kb {
			return ka < kb
		}
		return a.c.Ref < b.c.Ref
	})
	return refs, counts
}

func isExactPattern(p string) bool { return !strings.Contains(p, "*") }

// patternLines is the display's head: the repo and resource, then one
// line per matched pattern (exact patterns first) with counts by kind.
func patternLines(repo, resourceID string, counts map[string]map[string]int) []string {
	patterns := make([]string, 0, len(counts))
	for p := range counts {
		patterns = append(patterns, p)
	}
	sort.Slice(patterns, func(i, j int) bool {
		ei, ej := isExactPattern(patterns[i]), isExactPattern(patterns[j])
		if ei != ej {
			return ei
		}
		return patterns[i] < patterns[j]
	})
	head := []string{oneLine(fmt.Sprintf("%s via %q:", repo, resourceID))}
	for _, p := range patterns {
		var parts []string
		for _, k := range []string{"delete", "update", "create"} {
			if n := counts[p][k]; n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n, k))
			}
		}
		head = append(head, oneLine(fmt.Sprintf("matched %s: %s", p, strings.Join(parts, ", "))))
	}
	return head
}

// renderDisplay lays out the head lines, every option line, the gated
// refs and the count of ungated refs within displayMaxBytes, keeping
// room for the three count lines and for every option line.
func renderDisplay(head, optLines []string, refs []gatedRef, ungated int) string {
	optLen := 0
	for _, l := range optLines {
		optLen += len(l) + 1
	}
	budget := displayMaxBytes - 128
	var b strings.Builder
	for i, line := range head {
		if b.Len()+len(line)+1 > budget-optLen {
			fmt.Fprintf(&b, "... and %d more lines\n", len(head)-i)
			break
		}
		b.WriteString(line + "\n")
	}
	for _, line := range optLines {
		b.WriteString(line + "\n")
	}
	for i, g := range refs {
		line := oneLine(describeCommand(g.c))
		if b.Len()+len(line)+1 > budget {
			fmt.Fprintf(&b, "... and %d more gated refs\n", len(refs)-i)
			break
		}
		b.WriteString(line + "\n")
	}
	if ungated > 0 {
		fmt.Fprintf(&b, "+%d other refs in this push (not gated)\n", ungated)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// optionLines renders push options for the owner, one line each, or
// false when they cannot all be shown in full.
func optionLines(options []string) ([]string, bool) {
	if len(options) > displayMaxOptions {
		return nil, false
	}
	lines := make([]string, 0, len(options))
	total := 0
	for _, o := range options {
		line := "push option: " + strconv.QuoteToASCII(o)
		total += len(line) + 1
		if total > displayOptionsMaxBytes {
			return nil, false
		}
		lines = append(lines, line)
	}
	return lines, true
}

// kindRisk orders command kinds for the display: deletes, then updates,
// then creates.
func kindRisk(c pushCommand) int {
	switch commandKind(c) {
	case "delete":
		return 0
	case "update":
		return 1
	default:
		return 2
	}
}

// describeCommand renders one command for the owner.
func describeCommand(c pushCommand) string {
	switch commandKind(c) {
	case "create":
		return "create " + c.Ref + " at " + shortID(c.New)
	case "delete":
		return "delete " + c.Ref + " (was " + shortID(c.Old) + ")"
	default:
		return "update " + c.Ref + " " + shortID(c.Old) + ".." + shortID(c.New)
	}
}

func shortID(id string) string {
	if len(id) > 7 {
		return id[:7]
	}
	return id
}

// ── the gate ─────────────────────────────────────────────────────────────

// pushGate is the gate's outcome for one receive-pack POST.
type pushGate struct {
	gate, confirmationID, standingID string
	matched                          []string
	commands                         []drivers.PushCommand
	// refusal is set when the push must not proceed; the driver answers
	// it in-band.
	refusal *pushRefusal
}

// pushRefusal is an in-band answer: audit reason and status, the
// side-band remote lines and the per-ref ng message.
type pushRefusal struct {
	reason string
	status int
	remote []string
	ng     string
}

// gatePush applies push_refs_confirm to a parsed receive-pack POST. It
// returns nil when no pattern applies (the push and its audit are
// exactly as without the gate). Only when a command matches does it read the push-option
// section; an option section it cannot read, or options it cannot show
// the owner in full, refuse the push with a denial error before the
// approval service is asked. Since S-425 it may ask upstream which
// pushed refs are symbolic refs (symrefs.go); it never forwards the push
// while deciding.
func (d *Driver) gatePush(ctx context.Context, req *drivers.Request, pol *Policy, call *streamCall, agentID string) (*pushGate, error) {
	var snap *policy.Snapshot
	if req.Agent != nil {
		snap = req.Agent.Snapshot
	}
	patterns := scopedConfirmPatterns(req.Grant, pol, snap, call.repo)
	if len(patterns) == 0 {
		return nil, nil
	}
	g := &pushGate{gate: gateNone, commands: classifyCommands(call.commands)}
	perCmd, _ := matchConfirm(patterns, call.commands)
	// S-425: a ref no pattern matches may be an upstream alias of a gated
	// ref; ask upstream. A failed lookup refuses the push (fail closed).
	perCmd, notes, aliasErr := gateAliases(ctx, d.upstreamSymrefs(req, pol, agentID), patterns, call.commands, perCmd)
	if aliasErr != nil {
		g.matched = matchedPatterns(perCmd)
		return g.aliasCheckUnavailable(call.repo, unmatchedRefs(call.commands, perCmd), aliasErr), nil
	}
	matched := matchedPatterns(perCmd)
	if len(matched) == 0 {
		return g, nil
	}
	g.matched = matched
	gatedRefs := gatedRefList(call.commands, perCmd)

	options, err := gatedPushOptions(call)
	if err != nil {
		return nil, err
	}
	resourceID := req.Grant.ResourceID
	display, ok := pushDisplay(call.repo, resourceID, call.commands, perCmd, options, notes...)
	if !ok {
		return nil, drivers.Denied("push_options_undisplayable")
	}

	argsHash, err := pushArgsHash(resourceID, agentID, call.repo, call.commands, options)
	if d.conf == nil || agentID == "" || err != nil {
		return g.unavailable(call.repo, gatedRefs), nil
	}

	// Retry after approval: consume the presented id against the hash of
	// THIS body. Anything but an explicit allow is refused, and no new
	// request is opened implicitly.
	if req.ConfirmationID != "" {
		return d.consumeApproval(ctx, g, req.ConfirmationID, argsHash, call.repo, gatedRefs), nil
	}

	tool := pushToolIdentity(call.repo, matched)
	res, err := d.conf.CheckWithDisplay(ctx, resourceID, agentID, tool, argsHash, display)
	if err != nil || res == nil {
		return g.unavailable(call.repo, gatedRefs), nil
	}
	switch res.Mode {
	case "auto":
		g.gate, g.standingID = gateStanding, res.MatchedStandingGrantID
		return g, nil
	case "pending":
		if res.ConfirmationID == "" {
			return g.unavailable(call.repo, gatedRefs), nil
		}
		return g.pending(res.ConfirmationID, call.repo, gatedRefs, call.commands, options), nil
	default:
		return g.unavailable(call.repo, gatedRefs), nil
	}
}

// gatedPushOptions reads the push options of a gated push. A push-option
// section it cannot read, or one announced in a body it cannot inspect,
// is a denial.
func gatedPushOptions(call *streamCall) ([]string, error) {
	if call.push == nil {
		if announcesPushOptions(call.commands) {
			return nil, drivers.Denied("push_body_uninspectable")
		}
		return nil, nil
	}
	options, reason := call.push.readOptions(call.commands)
	if reason != "" {
		return nil, drivers.Denied(reason)
	}
	return options, nil
}

// consumeApproval spends a presented confirmation id against argsHash.
// Only an explicit allow releases the push.
func (d *Driver) consumeApproval(ctx context.Context, g *pushGate, id, argsHash, repo string, gatedRefs []string) *pushGate {
	g.confirmationID = id
	res, err := d.conf.Consume(ctx, id, argsHash)
	if err != nil || res == nil {
		return g.unavailable(repo, gatedRefs)
	}
	if !res.Allowed {
		return g.denied(res.Reason, repo, gatedRefs)
	}
	g.gate, g.standingID = gateApprovedOnce, res.MatchedStandingGrantID
	if res.Mode == "standing" {
		g.gate = gateStanding
	}
	return g
}

// gatedRefList is the refs of the gated commands, in push order.
func gatedRefList(cmds []pushCommand, perCmd [][]string) []string {
	var refs []string
	for i, c := range cmds {
		if len(perCmd[i]) > 0 {
			refs = append(refs, c.Ref)
		}
	}
	return refs
}

// pushRefsLine opens the owner-facing remote message about the gated
// refs of a push.
func pushRefsLine(repo string, gatedRefs []string) string {
	return "skquad: push to " + strings.Join(gatedRefs, ", ") + " on " + repo
}

func (g *pushGate) pending(id, repo string, gatedRefs []string, cmds []pushCommand, options []string) *pushGate {
	g.gate, g.confirmationID = gatePending, id
	g.refusal = &pushRefusal{
		reason: "confirmation_required",
		status: http.StatusAccepted,
		remote: []string{
			pushRefsLine(repo, gatedRefs) + " needs owner approval.",
			"Confirmation " + id + " was sent to the owner's inbox. Do not retry in a loop;",
			"you will get a message when it is decided. Then push exactly the approved refs with:",
			"  git -c http.extraHeader=\"" + confirmationHeader + ": " + id + "\" push origin " + retryRefspecs(cmds, options),
		},
		ng: "skquad: approval_pending " + id,
	}
	return g
}

func (g *pushGate) denied(reason, repo string, gatedRefs []string) *pushGate {
	code, detail := denialCode(reason)
	g.gate = gateDenied
	g.refusal = &pushRefusal{
		reason: "confirmation_denied:" + code,
		status: http.StatusForbidden,
		remote: []string{
			pushRefsLine(repo, gatedRefs) + " was not released (" + code + ").",
			denialHint(code, detail),
			"Nothing was pushed.",
		},
		ng: "skquad: " + code,
	}
	return g
}

func (g *pushGate) unavailable(repo string, gatedRefs []string) *pushGate {
	g.gate = gateUnavailable
	g.refusal = &pushRefusal{
		reason: "confirmation_unavailable",
		status: http.StatusServiceUnavailable,
		remote: []string{
			pushRefsLine(repo, gatedRefs) + " needs owner approval,",
			"but the approval service could not be reached. Nothing was pushed; try again later.",
		},
		ng: "skquad: confirmation_unavailable",
	}
	return g
}

// aliasCheckUnavailable (S-425) refuses a push whose unmatched refs could
// not be checked for upstream aliases of gated refs. It is transient, not
// a policy decision: the agent retries the same push later; no owner
// approval is opened.
func (g *pushGate) aliasCheckUnavailable(repo string, refs []string, err error) *pushGate {
	g.gate = gateUnavailable
	g.refusal = &pushRefusal{
		reason: "alias_check_unavailable",
		status: http.StatusServiceUnavailable,
		remote: []string{
			oneLine(fmt.Sprintf("skquad could not check upstream whether %s are aliases of approval-gated branches (%v).",
				strings.Join(refs, ", "), err)),
			"Nothing was pushed. This is temporary, not a policy decision: retry the same push later.",
		},
		ng: "skquad: alias_check_unavailable",
	}
	return g
}

// denialCode splits a CP consume reason ("denied_by_owner: not today")
// into its stable code and the free-text detail.
func denialCode(reason string) (string, string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "denied_by_owner", ""
	}
	code, detail, _ := strings.Cut(reason, ":")
	return oneLine(strings.TrimSpace(code)), oneLine(strings.TrimSpace(detail))
}

// denialHint tells the agent what to do about a consume refusal.
func denialHint(code, detail string) string {
	switch code {
	case "args_hash_mismatch":
		return "This push differs from the approved one; push without the header to ask again."
	case "denied_by_owner":
		if detail != "" {
			return "The owner denied it: " + detail
		}
		return "The owner denied it."
	case "approval_expired", "confirmation_expired":
		return "The approval expired; push without the header to ask again."
	case "denied_replayed":
		return "This confirmation was already used; push without the header to ask again."
	case "confirmation_pending":
		return "The owner has not decided yet; wait for the message, then retry with the header."
	case "grant_revoked":
		return "This agent no longer holds the grant for this resource."
	case "standing_grant_not_live":
		return "The standing approval is no longer live; push without the header to ask again."
	default:
		if detail != "" {
			return "Reason: " + code + ": " + detail
		}
		return "Reason: " + code
	}
}

// retryRefspecs spells the push's refspecs for the retry hint so that
// running it reproduces the command list the approval is bound to,
// whatever the agent's local branches are called or point at:
// "+<new id>:<ref>" for updates and creates, ":<ref>" for deletes. The
// "+" lets a forced update through git's client-side fast-forward
// check; it cannot widen the approval, which binds the old id too (if
// the ref has moved, the hash differs and the retry is refused). Push
// options are not refspecs; the hint asks for them separately. Every
// option and refspec is quoted for a POSIX shell when it holds anything
// outside a conservative safe set.
func retryRefspecs(cmds []pushCommand, options []string) string {
	if len(cmds) > retryRefspecMax {
		return "<the same refspecs>"
	}
	specs := make([]string, 0, len(cmds)+2*len(options))
	for _, o := range options {
		specs = append(specs, "-o", shellQuote(o))
	}
	for _, c := range cmds {
		// git allows shell metacharacters in ref names (";", "$",
		// "|", "`", "(", ...), so each refspec is quoted like the
		// options: the agent runs this line in a shell.
		switch commandKind(c) {
		case "delete":
			specs = append(specs, shellQuote(":"+c.Ref))
		case "create":
			specs = append(specs, shellQuote(c.New+":"+c.Ref))
		default:
			specs = append(specs, shellQuote("+"+c.New+":"+c.Ref))
		}
	}
	out := strings.Join(specs, " ")
	if len(out) > retryHintMaxLen {
		return "<the same refspecs>"
	}
	return out
}

// shellQuote quotes s for a POSIX shell when it holds anything beyond
// a conservative safe set.
func shellQuote(s string) string {
	safe := s != ""
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.,:=/+@%", c)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
