package httpapi

// S-330: built-in WAIT_FOR — endpoints + the control-plane poller.
//
// An agent creates a wait ("wake me when this URL says done"); the
// poller fetches and evaluates it in plain code on an interval — zero
// tokens while waiting — and wakes the agent exactly once on match or
// deadline expiry through the canonical wake path (materialized task +
// busy mirror, the same mechanism S-281 cron fires through). The check
// is fully generic (URL + done_when): the platform holds no CI- or
// vendor-specific concept.
//
// Fetch posture (all enforced here, not in the agent): HTTPS only,
// DNS-resolved addresses must be public unicast (no loopback /
// private / link-local / multicast — the control plane must not become
// an SSRF proxy into the cluster), response body capped, redirects
// never followed, per-request timeout. The interval/deadline floors
// (domain/waits.go) keep minutes-scale waits agent-side by design.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	// DefaultWaitPollTick is how often the poller sweeps due waits.
	// Waits themselves check no faster than every 10 minutes, so a
	// minute-granularity sweep is plenty.
	DefaultWaitPollTick = 60 * time.Second
	// waitClaimSafetyNet: how long a claimed-but-unfinished check waits
	// before re-claim after a worker crash.
	waitClaimSafetyNet = 5 * time.Minute
	// maxWaitFailures: consecutive check failures before auto-disable.
	maxWaitFailures = 5
	// waitBatch caps waits claimed per tick.
	waitBatch = 20
	// defaultMaxActiveWaits is the per-agent cap when the policy omits
	// maxActiveWaits.
	defaultMaxActiveWaits = 10
	// waitFetchTimeout bounds one HTTP GET.
	waitFetchTimeout = 10 * time.Second
	// waitMaxBodyBytes caps the response body read for matching.
	waitMaxBodyBytes = 1 << 20 // 1 MiB
)

// waitFetcher performs one outbound check. Injected so tests never
// touch the network and the SSRF posture lives in exactly one place.
type waitFetcher func(ctx context.Context, url, bearer string) (int, []byte, error)

// newGuardedFetcher builds the production fetcher: HTTPS-only client
// whose dial step rejects any non-public address.
// guardedDial resolves the host and rejects any non-public address
// before a connection is attempted (SSRF posture, extracted from
// newGuardedFetcher for readability / S3776).
func guardedDial(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}
	for _, ip := range ips {
		if !isPublicUnicast(ip.IP) {
			return nil, fmt.Errorf("%s resolves to a non-public address", host)
		}
	}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

// fetchGuarded performs one GET with the guarded client and returns the
// status plus a size-capped body.
func fetchGuarded(client *http.Client, ctx context.Context, url, bearer string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, waitMaxBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func newGuardedFetcher() waitFetcher {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Timeout: waitFetchTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return guardedDial(ctx, dialer, network, addr)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return func(ctx context.Context, url, bearer string) (int, []byte, error) {
		return fetchGuarded(client, ctx, url, bearer)
	}
}

// isPublicUnicast is the SSRF line: loopback, private (RFC1918/4193),
// link-local (incl. cloud metadata 169.254.169.254), multicast and
// unspecified addresses are all rejected.
func isPublicUnicast(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsUnspecified()
}

// RunWaitPoller loops until ctx is cancelled, sweeping due waits every
// interval. Same survival posture as the cron scheduler: sweep
// failures are logged, never fatal. Safe on every replica: the claim
// is atomic.
func RunWaitPoller(ctx context.Context, store Store, interval time.Duration) {
	RunWaitPollerWithFetcher(ctx, store, interval, newGuardedFetcher())
}

// RunWaitPollerWithFetcher is the testable seam (fetcher injection).
func RunWaitPollerWithFetcher(ctx context.Context, store Store, interval time.Duration, fetch waitFetcher) {
	if interval <= 0 {
		interval = DefaultWaitPollTick
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if fired, err := TickWaitsOnce(ctx, store, time.Now().UTC(), fetch); err != nil {
				slog.Warn("wait poll sweep failed", "error", err)
				continue
			} else if fired > 0 {
				slog.Info("fired waits", "count", fired)
			}
		}
	}
}

// TickWaitsOnce claims and checks everything due at `now`. Exported
// for deterministic tests. Returns the number of waits fired
// (matched or expired).
func TickWaitsOnce(ctx context.Context, store Store, now time.Time, fetch waitFetcher) (int, error) {
	waits, err := store.ClaimDueWaits(ctx, now, waitBatch, waitClaimSafetyNet)
	if err != nil {
		return 0, err
	}
	fired := 0
	for _, w := range waits {
		if checkWait(ctx, store, w, now, fetch) {
			fired++
		}
	}
	return fired, nil
}

// recordWaitFailure logs a failed check and lets the store decide when
// the wait is auto-disabled after maxWaitFailures consecutive failures.
func recordWaitFailure(ctx context.Context, store Store, waitID string, now time.Time, cause error) {
	reason := fmt.Sprintf("auto-disabled after %d consecutive failures: %v", maxWaitFailures, cause)
	if ferr := store.FailWaitCheck(ctx, waitID, now, maxWaitFailures, reason); ferr != nil {
		slog.Error("recording wait failure", "wait", waitID, "error", ferr)
	}
}

// matchWaitResponse applies the done_when predicate to one fetch result.
func matchWaitResponse(dw *domain.DoneWhen, status int, body []byte) (bool, string) {
	statusOK := status >= 200 && status < 300
	if dw.StatusCode != 0 {
		statusOK = status == dw.StatusCode
	}
	matched, snippet := false, ""
	if statusOK {
		if matched, snippet = domain.MatchJSON(dw, body); !matched {
			matched, snippet = domain.MatchContains(dw, body)
		}
	}
	return matched, snippet
}

// finishWait records a terminal (matched/expired) outcome and fires the
// wake; returns true only when the wait actually fired.
// waitFiring bundles the terminal outcome fields for finishWait
// (S107: keeps the parameter count under the limit).
type waitFiring struct {
	status  string
	note    string
	snippet string
	reason  string
}

// finishWait records a terminal (matched/expired) outcome and fires the
// wake; returns true only when the wait actually fired.
func finishWait(ctx context.Context, store Store, w *domain.Wait, now time.Time, f waitFiring) bool {
	if err := store.FinishWaitCheck(ctx, w.ID, storage.WaitCheckOutcome{
		CheckedAt: now, Status: f.status, NextCheckAt: time.Time{}, Enabled: false, Snippet: f.snippet, Reason: f.reason,
	}); err != nil {
		slog.Error("finishing wait", "wait", w.ID, "status", f.status, "error", err)
		return false
	}
	fireWait(ctx, store, w, now, f.status, f.note)
	return true
}

// checkWait performs one claimed wait's check and records the outcome.
// Returns true when the wait fired (matched or expired).
func checkWait(ctx context.Context, store Store, w *domain.Wait, now time.Time, fetch waitFetcher) bool {
	dw, err := domain.ValidateDoneWhen(w.DoneWhen)
	if err != nil {
		// Validated at creation; a failure here means the row was
		// corrupted underneath us.
		recordWaitFailure(ctx, store, w.ID, now, err)
		return false
	}
	status, body, err := fetch(ctx, w.URL, w.Bearer)
	if err != nil {
		recordWaitFailure(ctx, store, w.ID, now, err)
		return false
	}
	matched, snippet := matchWaitResponse(dw, status, body)
	switch {
	case matched:
		note := fmt.Sprintf("Condition matched (HTTP %d). Response excerpt: %s", status, snippet)
		return finishWait(ctx, store, w, now, waitFiring{
			status: domain.WaitStatusMatched, note: note, snippet: snippet, reason: "condition matched",
		})
	case !now.Before(w.Deadline):
		note := fmt.Sprintf("Deadline %s passed without the condition becoming true (last HTTP %d).",
			w.Deadline.UTC().Format(time.RFC3339), status)
		return finishWait(ctx, store, w, now, waitFiring{
			status: domain.WaitStatusExpired, note: note, reason: "deadline passed",
		})
	default:
		next := now.Add(time.Duration(w.IntervalSeconds) * time.Second)
		if err := store.FinishWaitCheck(ctx, w.ID, storage.WaitCheckOutcome{
			CheckedAt: now, Status: domain.WaitStatusPending, NextCheckAt: next, Enabled: true,
		}); err != nil {
			slog.Error("re-arming wait", "wait", w.ID, "error", err)
		}
		return false
	}
}

// noteWaitOnLinkedTask appends a thread note to the task the wait
// carried (extracted from fireWait for S3776).
func noteWaitOnLinkedTask(ctx context.Context, store Store, w *domain.Wait, body, status string) {
	linked, err := store.GetTask(ctx, w.TaskID)
	if err != nil {
		return
	}
	payload, _ := json.Marshal(map[string]string{"message": trimRunes(body, 4000), "task_id": linked.ID, "wait_status": status})
	toAgent := linked.AssigneeAgentID
	if toAgent == "" {
		toAgent = w.AgentID
	}
	if _, err := store.CreateMessage(ctx, &domain.Message{
		FromType:  "agent",
		FromID:    w.AgentID,
		ToAgentID: toAgent,
		SquadID:   w.SquadID,
		Type:      domain.MessageReply,
		Payload:   payload,
		Status:    domain.MessageDelivered,
	}); err != nil {
		slog.Warn("wait fire: thread note failed", "wait", w.ID, "error", err)
	}
}

// fireWait wakes the owning agent through the canonical path: a
// materialized task on the agent's board plus the busy mirror (exactly
// deliverScheduledJob's mechanism), plus a thread note on the linked
// task when the wait carried one.
func fireWait(ctx context.Context, store Store, w *domain.Wait, firedAt time.Time, status, note string) {
	if blocked, err := store.IsAgentBudgetBlocked(ctx, w.AgentID, currentBudgetPeriod(firedAt)); err == nil && blocked {
		return
	}
	agent, err := store.GetAgent(ctx, w.AgentID)
	if err != nil {
		slog.Warn("wait fire: agent unavailable", "wait", w.ID, "agent", w.AgentID, "error", err)
		return
	}
	board, err := store.GetBoard(ctx, w.SquadID)
	if err != nil {
		slog.Warn("wait fire: board unavailable", "wait", w.ID, "squad", w.SquadID, "error", err)
		return
	}
	label := strings.TrimSpace(w.Title)
	if label == "" {
		label = w.URL
	}
	title := fmt.Sprintf("Wait resolved: %s", label)
	if status == domain.WaitStatusExpired {
		title = fmt.Sprintf("Wait expired: %s", label)
	}
	body := fmt.Sprintf("Your wait_for on `%s` finished.\n\n%s\n\n---\nWait %s (%s) fired at %s",
		w.URL, note, w.ID, status, firedAt.UTC().Format(time.RFC3339))
	task := &domain.Task{
		BoardID:         board.ID,
		SquadID:         w.SquadID,
		Title:           trimRunes(title, maxScheduledJobTitle),
		Description:     trimRunes(body, maxAgentMemoryContentChars),
		Status:          domain.TaskTodo,
		AssigneeAgentID: w.AgentID,
		CreatedByType:   w.CreatedByType,
		CreatedByID:     w.CreatedByID,
	}
	if _, err := store.CreateTask(ctx, task); err != nil {
		slog.Warn("wait fire: materialize task failed", "wait", w.ID, "error", err)
		return
	}
	if w.TaskID != "" {
		noteWaitOnLinkedTask(ctx, store, w, body, status)
	}
	if err := store.SetAgentStatus(ctx, agent.ID, domain.AgentBusy); err != nil {
		slog.Warn("wait fire: busy mirror failed", "wait", w.ID, "error", err)
	}
}

// --- REST API (agent-scoped, authenticateAgent) --------------------------

type createWaitRequest struct {
	Title           string          `json:"title,omitempty"`
	URL             string          `json:"url"`
	Bearer          string          `json:"bearer,omitempty"`
	TaskID          string          `json:"task_id,omitempty"`
	IntervalSeconds int             `json:"interval_seconds"`
	Deadline        string          `json:"deadline"`
	DoneWhen        json.RawMessage `json:"done_when"`
}

func (s *Server) createWait(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	var req createWaitRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !s.waitForToolEnabled(w, r) {
		return
	}
	urlValue, err := domain.ValidateWaitURL(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}
	if _, err := domain.ValidateDoneWhen(req.DoneWhen); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_done_when", err.Error())
		return
	}
	if err := domain.ValidateWaitInterval(req.IntervalSeconds); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_interval", err.Error())
		return
	}
	deadline, err := time.Parse(time.RFC3339, strings.TrimSpace(req.Deadline))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_deadline", "deadline must be an RFC3339 timestamp")
		return
	}
	now := time.Now().UTC()
	if err := domain.ValidateWaitDeadline(deadline, now); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_deadline", err.Error())
		return
	}
	if len(req.Bearer) > domain.MaxWaitBearer {
		writeError(w, http.StatusBadRequest, "invalid_bearer", "bearer token too long")
		return
	}
	if req.TaskID != "" {
		task, err := s.store.GetTask(r.Context(), req.TaskID)
		if err != nil || task.AssigneeAgentID != principal.Agent.ID {
			writeError(w, http.StatusBadRequest, "invalid_task", "task_id must name one of your assigned tasks")
			return
		}
	}
	if err := s.enforceWaitCap(r, principal.Agent.ID); err != nil {
		writeError(w, http.StatusConflict, "too_many_active_waits", err.Error())
		return
	}
	created, err := s.store.CreateWait(s.pendingAgentAuditCtx(r, principal.Agent.ID, "wait.create", "wait", "", principal.Agent.SquadID, nil), &domain.Wait{
		AgentID:         principal.Agent.ID,
		SquadID:         principal.Agent.SquadID,
		Title:           trimRunes(strings.TrimSpace(req.Title), domain.MaxWaitTitle),
		URL:             urlValue,
		Bearer:          req.Bearer,
		TaskID:          req.TaskID,
		IntervalSeconds: req.IntervalSeconds,
		Deadline:        deadline.UTC(),
		DoneWhen:        req.DoneWhen,
		Enabled:         true,
		NextCheckAt:     now, // first check immediately: often already done
		CreatedByType:   "agent",
		CreatedByID:     principal.Agent.ID,
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) listWaits(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	waits, err := s.store.ListWaits(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"waits": waits})
}

func (s *Server) loadOwnWait(w http.ResponseWriter, r *http.Request) (*domain.Wait, bool) {
	principal := currentAgent(r.Context())
	item, err := s.store.GetWait(r.Context(), chi.URLParam(r, "waitID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if item.AgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "forbidden", "waits are scoped to the owning agent")
		return nil, false
	}
	return item, true
}

func (s *Server) getWait(w http.ResponseWriter, r *http.Request) {
	item, ok := s.loadOwnWait(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) deleteWait(w http.ResponseWriter, r *http.Request) {
	item, ok := s.loadOwnWait(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteWait(s.pendingAgentAuditCtx(r, currentAgent(r.Context()).Agent.ID, "wait.delete", "wait", item.ID, item.SquadID, nil), item.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// waitForToolEnabled rejects creation when the platform admin has
// disabled the wait_for builtin outright.
func (s *Server) waitForToolEnabled(w http.ResponseWriter, r *http.Request) bool {
	cfg, err := s.store.GetBuiltinTool(r.Context(), domain.BuiltinToolWaitFor)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusForbidden, "wait_for_disabled", "the wait_for built-in tool is not configured")
			return false
		}
		writeStorageError(w, err)
		return false
	}
	if !cfg.Enabled {
		writeError(w, http.StatusForbidden, "wait_for_disabled", "the wait_for built-in tool is disabled by platform policy")
		return false
	}
	return true
}

// enforceWaitCap enforces the wait_for policy maxActiveWaits per agent.
func (s *Server) enforceWaitCap(r *http.Request, agentID string) error {
	maxActive := defaultMaxActiveWaits
	if cfg, err := s.store.GetBuiltinTool(r.Context(), domain.BuiltinToolWaitFor); err == nil && len(cfg.Policy) > 0 {
		var policy struct {
			MaxActiveWaits *int `json:"maxActiveWaits"`
		}
		if err := json.Unmarshal(cfg.Policy, &policy); err == nil && policy.MaxActiveWaits != nil && *policy.MaxActiveWaits > 0 {
			maxActive = *policy.MaxActiveWaits
		}
	}
	waits, err := s.store.ListWaits(r.Context(), agentID)
	if err != nil {
		return err
	}
	active := 0
	for _, item := range waits {
		if item.Enabled {
			active++
		}
	}
	if active >= maxActive {
		return fmt.Errorf("you already have %d active waits (maxActiveWaits=%d); cancel or let one fire first", active, maxActive)
	}
	return nil
}
