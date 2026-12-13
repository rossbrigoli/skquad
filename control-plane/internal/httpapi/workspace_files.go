package httpapi

// S-332: Workspace explorer file API.
//
// Squad owners browse and manage their agent's workspace volume (the
// agent PVC mounted at /workspace in the pod) through the control-plane,
// which runs fixed argv commands inside the running agent pod via the
// Kubernetes exec subresource (kube.AgentPodExec). Design decisions,
// also on the card:
//
//   - NO shell: every operation is one exec of a known binary
//     (find/stat/cat/tee/mkdir/mv/cp/rm) with the path as a separate
//     argv element, so user paths can never be interpreted as commands.
//   - Paths are client-relative ("notes/plan.md"), canonicalized with
//     path.Clean under the workspace root, and jailed there — ".." can
//     never escape, absolute paths are re-rooted, not honored.
//   - The agent must have a Running pod (idle agents answer 409 with a
//     wake hint); the PVC content survives restarts either way.
//   - Uploads stream through exec stdin (tee) with a hard size cap;
//     downloads stream exec stdout straight to the response (binary-safe).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
)

// workspaceRoot mirrors the operator's defaultWorkspaceMountPath.
const workspaceRoot = "/workspace"

// workspaceUploadCap bounds a single uploaded file (S-332 card: files
// agents hand to humans, not dataset dumps).
const workspaceUploadCap = 64 << 20 // 64 MiB

// AgentWorkspaceExec runs argv commands in an agent's Running pod.
// Satisfied by *kube.AgentPodExec; nil when K8s config is absent.
type AgentWorkspaceExec interface {
	ExecInAgentPod(ctx context.Context, agentID string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) error
}

var (
	errWorkspaceNoPod    = errors.New("agent has no running pod — wake it and try again")
	errWorkspaceNotFound = errors.New("workspace path not found")
	errWorkspaceBadPath  = errors.New("invalid workspace path")
)

// WorkspaceLeaseToucher extends the workspace browse lease on the Agent
// CR (WS-LEASE). Satisfied by *kube.AgentPodExec; nil in dev mode.
type WorkspaceLeaseToucher interface {
	PatchWorkspaceLease(ctx context.Context, agentID string, until time.Time) error
}

const (
	// workspaceLeaseDuration is how far ahead each browse request pushes
	// the lease; the operator keeps the pod up while it is fresh, so the
	// pod stays awake as long as browsing is active plus this tail.
	workspaceLeaseDuration = 5 * time.Minute
	// workspaceLeaseThrottle caps CR patches per agent while browsing a
	// listing (every request would otherwise hit the API server).
	workspaceLeaseThrottle = 60 * time.Second
)

// touchWorkspaceLease best-effort refreshes the browse lease for agentID.
// Failures are logged, never surfaced: the lease is an availability
// optimization, not an authorization check.
func (s *Server) touchWorkspaceLease(ctx context.Context, agentID string, force bool) {
	if s.workspaceLease == nil || agentID == "" {
		return
	}
	now := time.Now()
	if !force {
		s.wsLeaseMu.Lock()
		last, seen := s.wsLeaseLast[agentID]
		s.wsLeaseMu.Unlock()
		if seen && now.Sub(last) < workspaceLeaseThrottle {
			return
		}
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.workspaceLease.PatchWorkspaceLease(cctx, agentID, now.Add(workspaceLeaseDuration)); err != nil {
		log.Printf("workspace lease patch failed for agent %s: %v", agentID, err)
		return
	}
	s.wsLeaseMu.Lock()
	if s.wsLeaseLast == nil {
		s.wsLeaseLast = map[string]time.Time{}
	}
	s.wsLeaseLast[agentID] = now
	s.wsLeaseMu.Unlock()
}

// workspaceEntry is one listing row.
type workspaceEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // dir | file | symlink
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"` // RFC3339
}

// workspaceAbs canonicalizes a client-relative path under the workspace
// root. Anything ".." tries to climb is already cut by Clean("/"+rel);
// the root itself maps to "/workspace".
func workspaceAbs(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if strings.ContainsRune(rel, 0) {
		return "", errWorkspaceBadPath
	}
	clean := path.Clean("/" + strings.TrimPrefix(rel, "/"))
	if clean == "/" {
		return workspaceRoot, nil
	}
	return workspaceRoot + clean, nil
}

// workspaceRelDir renders the listing path for the client (root = "/").
func workspaceRelDir(abs string) string {
	if abs == workspaceRoot {
		return "/"
	}
	return strings.TrimPrefix(abs, workspaceRoot)
}

// mapWorkspaceExecErr normalizes exec failures for HTTP mapping.
func mapWorkspaceExecErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, kube.ErrNoRunningPod):
		return errWorkspaceNoPod
	default:
		return err
	}
}

// runWorkspace is the single funnel: exec + error mapping, stderr
// captured (command failures surface their message).
func (s *Server) runWorkspace(ctx context.Context, agentID string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	// WS-LEASE: every workspace browse keeps the pod awake.
	s.touchWorkspaceLease(ctx, agentID, false)
	var stderr strings.Builder
	err := s.workspaceExec.ExecInAgentPod(ctx, agentID, cmd, stdin, stdout, &stderr)
	if err == nil {
		return nil
	}
	mapped := mapWorkspaceExecErr(err)
	if mapped != err {
		return mapped
	}
	// "not found" from the in-pod tooling maps to a clean 404.
	msg := strings.ToLower(err.Error() + " " + stderr.String())
	if strings.Contains(msg, "no such file or directory") {
		return errWorkspaceNotFound
	}
	return err
}

// workspaceUnavailableMsg is returned when the control-plane has no
// Kubernetes exec transport (S1192: single definition, used by every
// workspace handler guard).
const workspaceUnavailableMsg = "workspace access (Kubernetes) is not configured on this control-plane"

// listWorkspace handles GET /agents/{agentID}/workspace?path=rel.
// One level per call (maxdepth 1) — the explorer lazy-loads the tree.
func (s *Server) listWorkspace(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	if s.workspaceExec == nil {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", workspaceUnavailableMsg)
		return
	}
	abs, err := workspaceAbs(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var out strings.Builder
	// %y: d/f/l; %s size; %T@ mtime epoch; %f name; NUL-terminated so
	// names with newlines survive. The terminator is the two-character
	// escape \0 that find itself renders as a NUL byte in its OUTPUT —
	// a real NUL byte inside an argv element cannot be execve'd and the
	// runtime fails the exec with exit 255 (workspace listing was dead
	// in the water from S-332 until this comment was written).
	cmd := []string{"find", abs, "-maxdepth", "1", "-printf", "%y|%s|%T@|%f\\0"}
	if err := s.runWorkspace(r.Context(), agent.ID, cmd, nil, &out); err != nil {
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
	entries := parseWorkspaceListing(out.String())
	writeJSON(w, http.StatusOK, map[string]any{
		"path":    workspaceRelDir(abs),
		"entries": entries,
	})
}

// parseWorkspaceListing turns find -printf output into sorted entries
// (dirs first, then by name). find prints the starting directory first —
// that first record is skipped.
func parseWorkspaceListing(raw string) []workspaceEntry {
	entries := []workspaceEntry{}
	records := strings.Split(raw, "\x00")
	for i, rec := range records {
		if i == 0 || rec == "" {
			continue
		}
		kind, sizeStr, mtimeStr, name, ok := cut4(rec)
		if !ok {
			continue
		}
		var mtime string
		if sec, err := strconv.ParseFloat(mtimeStr, 64); err == nil {
			mtime = time.Unix(int64(sec), 0).UTC().Format(time.RFC3339)
		}
		size, _ := strconv.ParseInt(sizeStr, 10, 64)
		typ := "file"
		switch kind {
		case "d":
			typ = "dir"
		case "l":
			typ = "symlink"
		}
		entries = append(entries, workspaceEntry{Name: name, Type: typ, Size: size, Mtime: mtime})
	}
	sortWorkspaceEntries(entries)
	return entries
}

func sortWorkspaceEntries(entries []workspaceEntry) {
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0; j-- {
			a, b := entries[j-1], entries[j]
			if b.Type == "dir" && a.Type != "dir" || (b.Type == a.Type && b.Name < a.Name) {
				entries[j-1], entries[j] = b, a
				continue
			}
			break
		}
	}
}

// cut4 splits "kind|size|mtime|name" on the first three bars (names may
// contain bars).
func cut4(rec string) (string, string, string, string, bool) {
	k, rest, ok := strings.Cut(rec, "|")
	if !ok {
		return "", "", "", "", false
	}
	size, rest, ok := strings.Cut(rest, "|")
	if !ok {
		return "", "", "", "", false
	}
	mt, name, ok := strings.Cut(rest, "|")
	if !ok {
		return "", "", "", "", false
	}
	return k, size, mt, name, true
}

// downloadWorkspace handles GET /agents/{agentID}/workspace/content?path=rel
// — streams the raw bytes as an attachment.
func (s *Server) downloadWorkspace(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	if s.workspaceExec == nil {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", workspaceUnavailableMsg)
		return
	}
	abs, err := workspaceAbs(r.URL.Query().Get("path"))
	if err != nil || abs == workspaceRoot {
		writeError(w, http.StatusBadRequest, "bad_request", "a file path under the workspace is required")
		return
	}
	// stat first: existence + size before committing to a streamed body.
	var sizeOut strings.Builder
	if err := s.runWorkspace(r.Context(), agent.ID, []string{"stat", "-c", "%s", "--", abs}, nil, &sizeOut); err != nil {
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
	size, _ := strconv.ParseInt(strings.TrimSpace(sizeOut.String()), 10, 64)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(abs)))
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	if err := s.runWorkspace(r.Context(), agent.ID, []string{"cat", "--", abs}, nil, w); err != nil {
		if errors.Is(err, errWorkspaceNotFound) || errors.Is(err, errWorkspaceNoPod) {
			// Nothing written yet at header level? headers are already
			// sent once runWorkspace streamed; only pre-stream failures
			// can reach here in practice.
			s.writeWorkspaceError(w, agent.ID, err)
			return
		}
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
}

// uploadWorkspace handles PUT /agents/{agentID}/workspace/content?path=rel
// with the raw file bytes as the body. Parent directories are created.
func (s *Server) uploadWorkspace(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	if s.workspaceExec == nil {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", workspaceUnavailableMsg)
		return
	}
	abs, err := workspaceAbs(r.URL.Query().Get("path"))
	if err != nil || abs == workspaceRoot {
		writeError(w, http.StatusBadRequest, "bad_request", "a file path under the workspace is required")
		return
	}
	body := http.MaxBytesReader(w, r.Body, workspaceUploadCap)
	if parent := path.Dir(abs); parent != workspaceRoot && parent != "." {
		if err := s.runWorkspace(r.Context(), agent.ID, []string{"mkdir", "-p", "--", parent}, nil, io.Discard); err != nil {
			s.writeWorkspaceError(w, agent.ID, err)
			return
		}
	}
	// tee writes stdin to the file and echoes to stdout — discard the
	// echo so nothing leaks back into the response.
	if err := s.runWorkspace(r.Context(), agent.ID, []string{"tee", "--", abs}, body, io.Discard); err != nil {
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": workspaceRelDir(abs)})
}

// workspacePathBody is the body for mkdir and delete.
type workspacePathBody struct {
	Path string `json:"path"`
}

// workspaceMoveBody is the body for move (rename/reorganize) and copy.
type workspaceMoveBody struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// createWorkspaceFolder handles POST /agents/{agentID}/workspace/mkdir.
func (s *Server) createWorkspaceFolder(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	if s.workspaceExec == nil {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", workspaceUnavailableMsg)
		return
	}
	var body workspacePathBody
	if !decodeJSON(w, r, &body) {
		return
	}
	abs, err := workspaceAbs(body.Path)
	if err != nil || abs == workspaceRoot {
		writeError(w, http.StatusBadRequest, "bad_request", "a folder path under the workspace is required")
		return
	}
	if err := s.runWorkspace(r.Context(), agent.ID, []string{"mkdir", "-p", "--", abs}, nil, io.Discard); err != nil {
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": workspaceRelDir(abs)})
}

// moveWorkspace handles POST /agents/{agentID}/workspace/move — mv,
// which covers both rename and moving between folders ("reorganize").
func (s *Server) moveWorkspace(w http.ResponseWriter, r *http.Request) {
	s.transferWorkspace(w, r, "mv")
}

// copyWorkspace handles POST /agents/{agentID}/workspace/copy — cp -r,
// the paste side of the explorer clipboard.
func (s *Server) copyWorkspace(w http.ResponseWriter, r *http.Request) {
	s.transferWorkspace(w, r, "cp")
}

func (s *Server) transferWorkspace(w http.ResponseWriter, r *http.Request, op string) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	if s.workspaceExec == nil {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", workspaceUnavailableMsg)
		return
	}
	var body workspaceMoveBody
	if !decodeJSON(w, r, &body) {
		return
	}
	from, err := workspaceAbs(body.From)
	if err != nil || from == workspaceRoot {
		writeError(w, http.StatusBadRequest, "bad_request", "source path is invalid")
		return
	}
	to, err := workspaceAbs(body.To)
	if err != nil || to == workspaceRoot {
		writeError(w, http.StatusBadRequest, "bad_request", "destination path is invalid")
		return
	}
	cmd := []string{op, "--", from, to}
	if op == "cp" {
		cmd = []string{"cp", "-r", "--", from, to}
	}
	if err := s.runWorkspace(r.Context(), agent.ID, cmd, nil, io.Discard); err != nil {
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": workspaceRelDir(from), "to": workspaceRelDir(to)})
}

// deleteWorkspace handles DELETE /agents/{agentID}/workspace?path=rel —
// recursive delete of one entry; the workspace root itself is refused.
func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	if s.workspaceExec == nil {
		writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", workspaceUnavailableMsg)
		return
	}
	abs, err := workspaceAbs(r.URL.Query().Get("path"))
	if err != nil || abs == workspaceRoot {
		writeError(w, http.StatusBadRequest, "bad_request", "a path under (not the root of) the workspace is required")
		return
	}
	if err := s.runWorkspace(r.Context(), agent.ID, []string{"rm", "-rf", "--", abs}, nil, io.Discard); err != nil {
		s.writeWorkspaceError(w, agent.ID, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": workspaceRelDir(abs)})
}

// writeWorkspaceError maps workspace exec failures to HTTP. The asleep
// case is NOT a dead end (WS-LEASE wake-on-browse): the browse lease is
// force-stamped so the operator scales the pod up, and the client gets
// 202 waking + Retry-After to poll.
func (s *Server) writeWorkspaceError(w http.ResponseWriter, agentID string, err error) {
	switch {
	case errors.Is(err, errWorkspaceNoPod):
		s.touchWorkspaceLease(context.Background(), agentID, true)
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":  "waking",
			"code":    "agent_waking",
			"message": "agent was asleep and is being woken; retry shortly",
		})
	case errors.Is(err, errWorkspaceNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, errWorkspaceBadPath):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		writeError(w, http.StatusBadGateway, "workspace_command_failed", fmt.Sprintf("workspace operation failed: %v", err))
	}
}

// newWorkspaceExec builds the S-332 exec client; nil (not error) when
// K8s config is absent so dev mode keeps working — handlers answer 503.
func newWorkspaceExec(cfg *config.Config) (*kube.AgentPodExec, error) {
	if cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return nil, nil
	}
	return kube.NewAgentPodExec(cfg)
}

// resolveWorkspaceExec follows the resolvePodRestarter pattern
// (explicit wins in tests; typed-nil guard).
func resolveWorkspaceExec(cfg *config.Config, explicit AgentWorkspaceExec) AgentWorkspaceExec {
	if explicit != nil {
		return explicit
	}
	built, err := newWorkspaceExec(cfg)
	if err != nil {
		log.Printf("workspace exec unavailable (agent workspace browser disabled): %v", err)
		return nil
	}
	if built == nil {
		return nil
	}
	return built
}
