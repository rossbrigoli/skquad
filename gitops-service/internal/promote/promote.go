// Package promote holds the gitops-service governance and the promote
// orchestration: validate the request against the component allowlist
// (global ∧ principal), edit exactly one image tag in exactly one
// allowlisted file, open a PR, and squash-merge it only when the
// component is configured auto_merge.
//
// The file edit is a targeted line rewrite, not a YAML round-trip: the
// values file is a hand-maintained GitOps file with comments and
// structure that must survive untouched. Only the single `tag:` line
// under the component's image key changes.
package promote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/gitops-service/internal/authn"
	"github.com/rossbrigoli/skquad/gitops-service/internal/config"
	"github.com/rossbrigoli/skquad/gitops-service/internal/gh"
)

// Governance result codes (deny codes double as error codes).
const (
	CodeUnknownComponent  = "unknown_component"     // not in the global allowlist → 403
	CodeComponentDenied   = "component_not_allowed" // not in the principal's allowlist → 403
	CodeInvalidTag        = "invalid_tag"           // → 400
	CodeDigestUnsupported = "digest_unsupported"    // → 400 (chart pins by tag)
	CodeNoChange          = "no_change"             // tag already at target → 400
	CodeRateLimited       = "rate_limited"          // → 429
	CodeFileNotFound      = "file_read_failed"      // → 502
	CodeEditFailed        = "tag_edit_failed"       // → 502
	CodeUpstreamFailed    = "github_failed"         // → 502
)

// Request is one promotion request.
type Request struct {
	Component string `json:"component"`
	Tag       string `json:"tag,omitempty"`
	Digest    string `json:"digest,omitempty"`
}

// Decision is the governance verdict for a request.
type Decision struct {
	Allowed bool
	Code    string
	Reason  string
}

// Validator enforces the global component allowlist, the principal
// allowlist, tag format, and a per-principal hourly quota.
type Validator struct {
	components map[string]config.Component
	limits     config.Limits

	mu       sync.Mutex
	activity map[string][]time.Time // principal id → promote timestamps
}

// NewValidator builds the validator from config.
func NewValidator(components map[string]config.Component, limits config.Limits) *Validator {
	return &Validator{components: components, limits: limits, activity: map[string][]time.Time{}}
}

// Validate checks the request against global ∧ principal policy.
func (v *Validator) Validate(p *authn.Principal, req Request) Decision {
	comp, ok := v.components[req.Component]
	if !ok {
		return Decision{Code: CodeUnknownComponent, Reason: "component is not in the gitops allowlist"}
	}
	if !p.AllowsComponent(req.Component) {
		return Decision{Code: CodeComponentDenied, Reason: "component is not in this principal's allowlist"}
	}
	if req.Digest != "" {
		return Decision{Code: CodeDigestUnsupported, Reason: "v1 promotes by tag only; the chart pins images by tag"}
	}
	if !config.ValidTag(req.Tag) {
		return Decision{Code: CodeInvalidTag, Reason: "tag must match [A-Za-z0-9][A-Za-z0-9._+-]{0,127}"}
	}
	if !v.allowRate(p.ID) {
		return Decision{Code: CodeRateLimited, Reason: "per-principal hourly promotion limit reached"}
	}
	_ = comp // comp carried through orchestration, not the decision
	return Decision{Allowed: true}
}

// Component exposes the allowlist entry for the orchestrator.
func (v *Validator) Component(name string) (config.Component, bool) {
	c, ok := v.components[name]
	return c, ok
}

func (v *Validator) allowRate(id string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	kept := v.activity[id][:0]
	for _, t := range v.activity[id] {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	if len(kept) >= v.limits.MaxPerHourPerPrincipal {
		v.activity[id] = kept
		return false
	}
	v.activity[id] = append(kept, now)
	return true
}

// ApplyTagEdit rewrites the single `tag:` line under `key:` in a YAML
// file's content. The key line must appear exactly once (as `key:` with
// nothing after the colon) and be followed within 6 lines by a `tag:`
// line. Anything ambiguous is an error — never a guess.
func ApplyTagEdit(content []byte, key, newTag string) ([]byte, error) {
	lines := strings.Split(string(content), "\n")
	keyLine := -1
	keyCount := 0
	for i, ln := range lines {
		if strings.TrimSpace(ln) == key+":" {
			if keyLine >= 0 {
				return nil, fmt.Errorf("ambiguous: %q appears %d times", key, keyCount+1)
			}
			keyLine = i
			keyCount++
		}
	}
	if keyLine < 0 {
		return nil, fmt.Errorf("key %q not found", key)
	}
	for i := keyLine + 1; i <= keyLine+6 && i < len(lines); i++ {
		trimmed := strings.TrimLeft(lines[i], " \t")
		if strings.HasPrefix(trimmed, "tag:") {
			indent := lines[i][:len(lines[i])-len(trimmed)]
			lines[i] = fmt.Sprintf("%stag: %q", indent, newTag)
			return []byte(strings.Join(lines, "\n")), nil
		}
		// Stop at the first line that is not deeper-indented than the key
		// (i.e. the next sibling key) — the tag must be directly under.
		if trimmed != "" && indentOf(lines[i]) <= indentOf(lines[keyLine]) {
			break
		}
	}
	return nil, fmt.Errorf("no tag: line under %q", key)
}

func indentOf(line string) int {
	n := 0
	for _, r := range line {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 8
		} else {
			break
		}
	}
	return n
}

// Result is a completed (or failed) promotion.
type Result struct {
	PromotionID string `json:"promotion_id"`
	Component   string `json:"component"`
	Tag         string `json:"tag"`
	PRNumber    int    `json:"pr_number,omitempty"`
	PRURL       string `json:"pr_url,omitempty"`
	State       string `json:"state"` // merged | awaiting_review | failed
	MergeError  string `json:"merge_error,omitempty"`
}

// GitHub is the subset of gh.Client the orchestrator uses (fakeable).
type GitHub interface {
	GetFile(ctx context.Context, path, ref string) (*gh.File, error)
	CommitFile(ctx context.Context, branch, baseBranch, path string, content []byte, message string) (string, error)
	CreatePR(ctx context.Context, title, head, base, body string) (*gh.PullRequest, error)
	GetPR(ctx context.Context, number int) (*gh.PullRequest, error)
	MergePR(ctx context.Context, number int, headSHA string) error
}

// Orchestrator runs the promote flow.
type Orchestrator struct {
	gh  GitHub
	cfg *config.Config
	val *Validator
}

// NewOrchestrator wires the flow.
func NewOrchestrator(client GitHub, cfg *config.Config, val *Validator) *Orchestrator {
	return &Orchestrator{gh: client, cfg: cfg, val: val}
}

// Run executes one promotion. dec.Allowed must be true.
func (o *Orchestrator) Run(ctx context.Context, p *authn.Principal, req Request) (*Result, error) {
	comp, ok := o.val.Component(req.Component)
	if !ok {
		return nil, errors.New("component vanished from allowlist")
	}
	id := newID()
	res := &Result{PromotionID: id, Component: req.Component, Tag: req.Tag}

	cur, err := o.gh.GetFile(ctx, comp.File, o.cfg.BaseBranch)
	if err != nil {
		return res, fmt.Errorf("%s: %w", CodeFileNotFound, err)
	}
	edited, err := ApplyTagEdit(cur.Content, comp.Key, req.Tag)
	if err != nil {
		return res, fmt.Errorf("%s: %w", CodeEditFailed, err)
	}
	if string(edited) == string(cur.Content) {
		return res, fmt.Errorf("%s: tag already at %s", CodeNoChange, req.Tag)
	}

	branch := fmt.Sprintf("gitops/promote-%s-%s-%s", req.Component, req.Tag, id[:8])
	msg := fmt.Sprintf("chore(gitops): promote %s to %s", req.Component, req.Tag)
	if _, err := o.gh.CommitFile(ctx, branch, o.cfg.BaseBranch, comp.File, edited, msg); err != nil {
		return res, fmt.Errorf("%s: %w", CodeUpstreamFailed, err)
	}
	body := fmt.Sprintf(
		"Automated promotion via skquad gitops-service.\n\n"+
			"- component: `%s`\n- tag: `%s`\n- file: `%s` (key `%s`)\n- principal: `%s`\n- promotion: `%s`\n",
		req.Component, req.Tag, comp.File, comp.Key, p.ID, id)
	pr, err := o.gh.CreatePR(ctx, msg, branch, o.cfg.BaseBranch, body)
	if err != nil {
		return res, fmt.Errorf("%s: %w", CodeUpstreamFailed, err)
	}
	res.PRNumber, res.PRURL = pr.Number, pr.HTMLURL

	if !comp.AutoMerge {
		res.State = "awaiting_review"
		return res, nil
	}
	// Fresh fetch: mergeable is computed asynchronously on create.
	fresh := pr
	if len(pr.HTMLURL) > 0 {
		if got, err := o.gh.GetPR(ctx, pr.Number); err == nil {
			fresh = got
		}
	}
	if fresh.Mergeable == nil || !*fresh.Mergeable {
		res.State = "awaiting_review"
		res.MergeError = "not mergeable yet; re-check via GET /status"
		return res, nil
	}
	if err := o.gh.MergePR(ctx, pr.Number, fresh.Head.SHA); err != nil {
		res.State = "awaiting_review"
		res.MergeError = "merge failed; owner may merge manually"
		return res, nil
	}
	res.State = "merged"
	return res, nil
}

// GetPR exposes PR status for the /status endpoint.
func (o *Orchestrator) GetPR(ctx context.Context, number int) (*gh.PullRequest, error) {
	return o.gh.GetPR(ctx, number)
}

// IsCode reports whether s is a known governance code.
func IsCode(s string) bool {
	switch s {
	case CodeUnknownComponent, CodeComponentDenied, CodeInvalidTag, CodeDigestUnsupported,
		CodeNoChange, CodeRateLimited, CodeFileNotFound, CodeEditFailed, CodeUpstreamFailed:
		return true
	}
	return false
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
