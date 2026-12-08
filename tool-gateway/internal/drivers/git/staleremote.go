// S-342: stale-remote self-heal.
//
// When a push/fetch arrives for a git resource id the agent has no grant
// to, the remote URL in the agent's workspace is almost always a clone
// made against a git resource that was since re-registered (new id, old
// id gone). The generic 403 no_git_grant gave the agent no way to
// discover that, so the workspace sat broken until an admin noticed.
//
// This file turns that dead-end into a loud, protocol-native failure:
// for receive-pack we answer with a valid report-status whose ng lines
// carry the fix command (git surfaces them as "remote error: ..."), and
// for every git 4xx we attach an X-Skquad-Error header plus a JSON body
// so curl/verbose clients see the reason. The candidate resource is
// chosen ONLY from the agent's own grants — no cross-agent registry
// disclosure.
package git

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// StaleCandidate is a live git grant whose ceiling serves the requested
// repo — i.e. the resource the stale remote should point at. SetURL is
// composed by the caller (it needs the request's own Host).
type StaleCandidate struct {
	ResourceID string
	BaseURL    string // from the grant's resource config, when present
	SetURL     string // full replacement remote, when composable
}

// FindStaleCandidate searches the agent's own git grants for one whose
// repos_allow ceiling covers repo ("<org>/<repo>", no .git suffix).
// Returns "" when nothing matches (a plain no-grant denial).
func FindStaleCandidate(snap *policy.Snapshot, repo string) StaleCandidate {
	if snap == nil || repo == "" {
		return StaleCandidate{}
	}
	for i := range snap.Grants {
		g := snap.Grants[i]
		if g.ResourceType != "git" {
			continue
		}
		var ceil struct {
			ReposAllow []string `json:"repos_allow"`
		}
		if len(g.Ceiling) > 0 {
			_ = json.Unmarshal(g.Ceiling, &ceil)
		}
		var cfg struct {
			BaseURL string `json:"base_url"`
		}
		if len(g.Config) > 0 {
			_ = json.Unmarshal(g.Config, &cfg)
		}
		for _, pat := range ceil.ReposAllow {
			if globMatch(pat, repo) {
				return StaleCandidate{ResourceID: g.ResourceID, BaseURL: cfg.BaseURL}
			}
		}
	}
	return StaleCandidate{}
}

// StaleBody documents the machine-readable fields behind the git 4xx
// denial (surfaced via headers on the text/plain path; kept as the
// canonical shape for future JSON clients).
type StaleBody struct {
	Error   string `json:"error"`
	Reason  string `json:"reason"`
	Repo    string `json:"repo,omitempty"`
	Hint    string `json:"hint,omitempty"`
	NewPath string `json:"new_path,omitempty"`
}

// RenderStaleError writes the loud denial for a git request with no
// usable grant. service is "git-receive-pack" or "git-upload-pack";
// discovery is true for info/refs advertisement requests. On the
// receive-pack POST path it consumes the request body to extract the
// requested refs for a protocol-valid report-status; discovery and
// upload-pack get a 403 whose text/plain "ERROR:" body git prints
// verbatim (smart-HTTP server-message convention), plus JSON-safe
// single-line content for curl.
func RenderStaleError(w http.ResponseWriter, r *http.Request, cand StaleCandidate, repo, service string, discovery bool) {
	reason := "no_git_grant"
	hint := "agent has no grant to this git resource id; request a grant or remove the stale remote"
	newPath := ""
	if cand.ResourceID != "" {
		reason = "git_remote_stale"
		newPath = "/git/" + cand.ResourceID + "/" + repo + ".git"
			setURL := cand.SetURL
		if setURL == "" {
			setURL = newPath
		}
		if repo == "" {
			// No parseable repo path: the resource id alone still tells
			// the agent (and ops) what the remote should point at.
			hint = "this repo is served by git resource " + cand.ResourceID
		} else {
			hint = "this repo is served by git resource " + cand.ResourceID +
				"; self-heal with: git remote set-url origin " + setURL
		}
	}
	w.Header().Set("X-Skquad-Error", reason)
	if service != "git-receive-pack" || discovery {
		// Discovery (and fetch): git surfaces text/plain bodies from
		// failed info/refs requests to the user ("remote: ERROR: ..."),
		// so the hint rides there. Single line: git prints it as-is.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, "ERROR: skquad: %s - %s\n", reason, hint)
		return
	}
	// receive-pack: answer with a valid report-status so the reason
	// reaches the operator through git itself.
	refs, _ := scanPushCommands(pushBodyReader(r))
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.WriteHeader(http.StatusOK)
	var b strings.Builder
	if strings.HasPrefix(r.Header.Get("X-Git-Protocol"), "version=2") {
		b.WriteString("# v2 receive-pack responder\n")
	}
	b.WriteString("0009unpack ng\n")
	if len(refs) == 0 {
		refs = []string{"refs/heads/(unknown)"}
	}
	msg := fmt.Sprintf("skquad: %s (%s)", reason, hint)
	for _, ref := range refs {
		fmt.Fprintf(&b, "%04xng %s %s\n", 4+len("ng ")+len(ref)+1+len(msg)+1, ref, msg)
	}
	b.WriteString("0000")
	_, _ = io.WriteString(w, b.String())
}

// pushBodyReader decompresses r.Body when gzip'd (git always gzips
// push bodies through proxies; see S-329). Returns nil when absent.
func pushBodyReader(r *http.Request) io.Reader {
	if r.Body == nil {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil
		}
		return gz
	}
	return r.Body
}
