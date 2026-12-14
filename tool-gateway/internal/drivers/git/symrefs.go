package git

// Symref aliases of gated refs (S-425, ADR-0025 finding F2c).
//
// An upstream symbolic ref that points at a gated ref (for example
// refs/heads/master -> refs/heads/main) lets a push to the alias move the
// gated ref. The receive-pack advertisement does not show symref targets,
// so push_refs_confirm patterns alone cannot see it.
//
// When a push to a repo with push_refs_confirm patterns updates a ref
// that no pattern matches, the gate asks upstream which of those refs are
// symbolic refs: one protocol v2 ls-refs request with the symrefs
// attribute and a ref-prefix per ref, over the resource's own credential
// and the same egress guard as the push. A ref whose target (followed
// through the returned symrefs) matches a pattern is gated by that
// pattern. Pushes to repos without patterns, and pushes whose refs all
// match a pattern directly, make no request.
//
// Fail closed. When the lookup cannot answer (no credential, an upstream
// error or timeout, a response that is not a v2 ls-refs answer, or one
// over the size bound) nothing is pushed and the push is refused in-band
// as alias_check_unavailable: a transient failure the agent retries, not
// a policy decision, so no owner approval is opened for it. When the
// answer is deterministic but unusable (more unmatched refs than one
// request may name, or a symref chain that loops or is too long) every
// unmatched ref is held under every pattern for the owner, and the
// owner's display says why.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
)

const (
	// symrefLookupTimeout bounds the ls-refs round trip.
	symrefLookupTimeout = 10 * time.Second
	// symrefMaxResponse bounds the ls-refs answer read.
	symrefMaxResponse = 1 << 20
	// symrefMaxPrefixes bounds the refs asked about in one request; a
	// push with more unmatched refs fails closed.
	symrefMaxPrefixes = 256
	// symrefMaxDepth bounds following a chain of symrefs.
	symrefMaxDepth = 5
)

// symrefLookup answers, for the given refs, which are symbolic refs and
// their targets. A nil map with a nil error means none are.
type symrefLookup func(ctx context.Context, refs []string) (map[string]string, error)

// upstreamSymrefs builds the lookup for one push: the resource's
// credential, the upload-pack endpoint of the pushed repo, and the
// egress-guarded client.
func (d *Driver) upstreamSymrefs(req *drivers.Request, pol *Policy, agentID string) symrefLookup {
	return func(ctx context.Context, refs []string) (map[string]string, error) {
		if len(refs) > symrefMaxPrefixes {
			return nil, errTooManyRefs
		}
		httpReq, client, err := d.lsRefsHTTPRequest(ctx, req, pol, agentID, refs)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, symrefLookupTimeout)
		defer cancel()
		resp, err := client.Do(httpReq.WithContext(ctx)) // #nosec G704 -- governed egress: the upstream is the grant-validated resource and every dial is pinned by the netguard SSRF guard
		if err != nil {
			return nil, fmt.Errorf("upstream: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("upstream answered %d", resp.StatusCode)
		}
		return parseLsRefs(io.LimitReader(resp.Body, symrefMaxResponse+1))
	}
}

// lsRefsHTTPRequest builds the authenticated ls-refs POST to the pushed
// repo's upload-pack endpoint and the egress-guarded client for it.
func (d *Driver) lsRefsHTTPRequest(ctx context.Context, req *drivers.Request, pol *Policy, agentID string, refs []string) (*http.Request, *http.Client, error) {
	if d.creds == nil || agentID == "" {
		return nil, nil, errors.New("credentials unavailable")
	}
	secret, err := d.creds.Resolve(ctx, req.Resource, agentID)
	if err != nil {
		return nil, nil, errors.New("credentials unavailable")
	}
	path, ok := strings.CutSuffix(req.Path, ServiceReceivePack)
	if !ok {
		return nil, nil, errors.New("not a receive-pack path")
	}
	target, err := joinURL(pol.BaseURL, path+ServiceUploadPack, "")
	if err != nil {
		return nil, nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(lsRefsRequest(refs)))
	if err != nil {
		return nil, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	httpReq.Header.Set("Accept", "application/x-git-upload-pack-result")
	httpReq.Header.Set("Git-Protocol", "version=2")
	if err := injectAuth(httpReq, secret); err != nil {
		return nil, nil, err
	}
	allowPrivate := strings.EqualFold(strings.TrimSpace(req.Grant.EgressClass), "internal")
	return httpReq, d.upstreamClient(target, allowPrivate), nil
}

// lsRefsRequest is a protocol v2 ls-refs command asking for the symref
// targets of refs.
func lsRefsRequest(refs []string) []byte {
	var b bytes.Buffer
	b.WriteString(pktLine("command=ls-refs\n"))
	b.WriteString("0001") // delim-pkt: the arguments follow
	b.WriteString(pktLine("symrefs\n"))
	for _, r := range refs {
		b.WriteString(pktLine("ref-prefix " + r + "\n"))
	}
	b.WriteString("0000")
	return b.Bytes()
}

// parseLsRefs reads an ls-refs answer: one pkt per ref,
// "<oid|unborn> SP <ref> [SP <attribute>]*", up to a flush-pkt. It
// returns the symref targets. Anything else is an error, so a server
// that does not speak protocol v2 fails closed.
func parseLsRefs(r io.Reader) (map[string]string, error) {
	targets := map[string]string{}
	hdr := make([]byte, pktLineHeaderLen)
	read := 0
	for {
		payload, flush, reason := nextPkt(r, hdr)
		if reason != "" {
			return nil, errNotLsRefs
		}
		if flush {
			return targets, nil
		}
		read += len(payload) + pktLineHeaderLen
		if read > symrefMaxResponse {
			return nil, errors.New("ls-refs answer too large")
		}
		ref, target, err := parseLsRefLine(payload)
		if err != nil {
			return nil, err
		}
		if target != "" {
			targets[ref] = target
		}
	}
}

var errNotLsRefs = errors.New("ls-refs answer is not protocol v2")

// errTooManyRefs: the push names more unmatched refs than one lookup may
// ask about. Retrying cannot help, so the gate holds them for the owner.
var errTooManyRefs = fmt.Errorf("more than %d refs to check", symrefMaxPrefixes)

// parseLsRefLine reads one ls-refs line: its ref and symref target ("" if
// it has none).
func parseLsRefLine(payload []byte) (ref, target string, err error) {
	if bytes.IndexByte(payload, 0) >= 0 { // a v0 capability list
		return "", "", errNotLsRefs
	}
	fields := strings.Fields(strings.TrimSuffix(string(payload), "\n"))
	if len(fields) < 2 || (fields[0] != "unborn" && !isOID(fields[0])) {
		return "", "", errNotLsRefs
	}
	for _, attr := range fields[2:] {
		if t, ok := strings.CutPrefix(attr, "symref-target:"); ok && t != "" {
			target = t
		}
	}
	return fields[1], target, nil
}

// aliasChain lists the refs ref names through targets, in order. ok is
// false when ref is not a symref; deep is true when the chain loops or
// runs past symrefMaxDepth, and the caller then fails closed.
func aliasChain(targets map[string]string, ref string) (chain []string, ok, deep bool) {
	seen := map[string]bool{ref: true}
	for t, found := targets[ref]; found; t, found = targets[t] {
		if seen[t] || len(chain) == symrefMaxDepth {
			return chain, true, true
		}
		seen[t] = true
		chain = append(chain, t)
	}
	return chain, len(chain) > 0, false
}

// gateAliases extends perCmd (from matchConfirm) to the commands whose
// ref is an upstream alias of a gated ref, and returns display notes. It
// asks lookup only when some command is unmatched. A lookup that fails
// transiently is returned as err (the caller refuses the push, nothing
// goes upstream); one that cannot be answered for this push (too many
// refs) gates every unmatched command by every pattern.
func gateAliases(ctx context.Context, lookup symrefLookup, patterns []string, cmds []pushCommand, perCmd [][]string) ([][]string, []string, error) {
	unmatched := unmatchedRefs(cmds, perCmd)
	if len(unmatched) == 0 {
		return perCmd, nil, nil
	}
	if lookup == nil {
		return perCmd, nil, errors.New("no upstream lookup")
	}
	targets, err := lookup(ctx, unmatched)
	if errors.Is(err, errTooManyRefs) {
		for i := range cmds {
			if len(perCmd[i]) == 0 {
				perCmd[i] = append([]string(nil), patterns...)
			}
		}
		return perCmd, []string{oneLine(fmt.Sprintf(
			"could not check upstream for aliases of gated branches (%v); every ref in this push is held", err))}, nil
	}
	if err != nil {
		return perCmd, nil, err
	}
	var notes []string
	for i, c := range cmds {
		if len(perCmd[i]) > 0 {
			continue
		}
		var note string
		perCmd[i], note = aliasPatterns(targets, patterns, c.Ref)
		if note != "" {
			notes = append(notes, note)
		}
	}
	return perCmd, notes, nil
}

// unmatchedRefs is the unique refs of the commands no pattern matched.
func unmatchedRefs(cmds []pushCommand, perCmd [][]string) []string {
	var out []string
	seen := map[string]bool{}
	for i, c := range cmds {
		if len(perCmd[i]) == 0 && !seen[c.Ref] {
			seen[c.Ref] = true
			out = append(out, c.Ref)
		}
	}
	return out
}

// aliasPatterns is the patterns that gate ref through its upstream alias
// chain, and the display note when there are any.
func aliasPatterns(targets map[string]string, patterns []string, ref string) ([]string, string) {
	chain, ok, deep := aliasChain(targets, ref)
	if !ok {
		return nil, ""
	}
	if deep {
		return append([]string(nil), patterns...), oneLine(fmt.Sprintf(
			"%s is an alias upstream whose chain loops or is too long; it is held", ref))
	}
	var out []string
	for _, p := range patterns {
		if slices.ContainsFunc(chain, func(t string) bool { return confirmMatch(p, t) }) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, oneLine(fmt.Sprintf("%s is an alias of %s upstream", ref, chain[len(chain)-1]))
}

// matchedPatterns is the sorted unique set of patterns in perCmd.
func matchedPatterns(perCmd [][]string) []string {
	set := map[string]bool{}
	for _, ps := range perCmd {
		for _, p := range ps {
			set[p] = true
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
