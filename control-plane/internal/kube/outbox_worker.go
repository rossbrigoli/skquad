package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	defaultOutboxBatchSize = 20
	defaultOutboxLease     = 2 * time.Minute
	defaultOutboxRetry     = 30 * time.Second
	defaultOutboxInterval  = 5 * time.Second
)

type outboxWriter interface {
	UpsertSquad(ctx context.Context, squad *domain.Squad) error
	DeleteSquad(ctx context.Context, squad *domain.Squad) error
	UpsertAgent(ctx context.Context, agent *domain.Agent, identity *domain.AgentIdentity) error
	DeleteAgent(ctx context.Context, agent *domain.Agent) error
}

// RunOutboxWorker continuously applies durable Kubernetes intents until ctx is
// cancelled. It is intentionally small; the database lease gates concurrent API
// replicas so duplicate workers do not process the same event at once.
func RunOutboxWorker(ctx context.Context, store storage.KubernetesOutboxStore, writer outboxWriter) {
	ticker := time.NewTicker(defaultOutboxInterval)
	defer ticker.Stop()
	for {
		if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil && ctx.Err() == nil {
			slog.Warn("process kubernetes outbox", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ProcessOutboxOnce leases and applies one batch of pending/failed outbox
// events. It returns the number of leased events.
func ProcessOutboxOnce(ctx context.Context, store storage.KubernetesOutboxStore, writer outboxWriter) (int, error) {
	events, err := store.LeaseKubernetesOutbox(ctx, defaultOutboxBatchSize, defaultOutboxLease)
	if err != nil {
		return 0, err
	}
	for _, event := range events {
		if err := applyOutboxEvent(ctx, store, writer, event); err != nil {
			markErr := store.MarkKubernetesOutboxFailed(ctx, event.ID, err.Error(), retryDelay(event.Attempts))
			if markErr != nil {
				return len(events), fmt.Errorf("mark outbox event failed: %w", markErr)
			}
			continue
		}
		if err := store.MarkKubernetesOutboxApplied(ctx, event.ID); err != nil {
			return len(events), fmt.Errorf("mark outbox event applied: %w", err)
		}
	}
	return len(events), nil
}

// workspaceGrantReader provides the grant + registry lookups needed to derive
// an agent's workspace secrets at CR-apply time (ADR-0009). Both the memory
// and Postgres stores satisfy this.
type workspaceGrantReader interface {
	ListAgentPermissions(ctx context.Context, agentID string) ([]*domain.AgentPermission, error)
	GetResource(ctx context.Context, typ domain.ResourceType, id string) (*domain.RegistryResource, error)
}

// deriveWorkspaceSecrets maps an agent's active git workspace grants to
// Kubernetes Secret names. Stale grants (missing resource), non-git kinds,
// inactive resources, and unusable auth refs are skipped so one bad grant
// cannot block the whole CR sync.
func deriveWorkspaceSecrets(ctx context.Context, reader workspaceGrantReader, agent *domain.Agent) ([]domain.WorkspaceSecret, error) {
	perms, err := reader.ListAgentPermissions(ctx, agent.ID)
	if err != nil {
		return nil, fmt.Errorf("derive workspace secrets: list grants: %w", err)
	}
	secrets := []domain.WorkspaceSecret{}
	for _, perm := range perms {
		if perm.ResourceType != domain.ResProjectWorkspace {
			continue
		}
		ws, err := workspaceSecretForGrant(ctx, reader, agent.ID, perm)
		if err != nil {
			return nil, err
		}
		if ws != nil {
			secrets = append(secrets, *ws)
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return secrets[i].ResourceID < secrets[j].ResourceID })
	return secrets, nil
}

// workspaceSecretForGrant resolves one workspace grant to its Kubernetes
// Secret. It returns (nil, nil) when the grant must be skipped (missing,
// inactive, non-git, or unusable auth ref).
func workspaceSecretForGrant(ctx context.Context, reader workspaceGrantReader, agentID string, perm *domain.AgentPermission) (*domain.WorkspaceSecret, error) {
	res, err := reader.GetResource(ctx, domain.ResProjectWorkspace, perm.ResourceID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			slog.Warn("workspace grant points at missing resource; skipping", "agent", agentID, "resource", perm.ResourceID)
			return nil, nil
		}
		return nil, fmt.Errorf("derive workspace secrets: resource %s: %w", perm.ResourceID, err)
	}
	if res.Status != domain.ResourceActive {
		return nil, nil
	}
	var manifest struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(res.Manifest, &manifest); err != nil || manifest.Kind != "git" {
		return nil, nil
	}
	secretName := secretNameFromRef(res.AuthRef)
	if secretName == "" {
		slog.Warn("workspace resource has no usable auth_ref secret; skipping", "resource", res.ID)
		return nil, nil
	}
	return &domain.WorkspaceSecret{ResourceID: res.ID, SecretName: secretName}, nil
}

// deriveHasBrowser reports whether the agent holds a grant on an active mcp
// resource whose endpoint_config selects the browser driver (S-375,
// docs/browser-per-agent.md). A grant pointing at a missing resource is
// skipped like a stale workspace grant; any other read error fails the
// CR sync so a transient store error cannot delete the agent's browser
// pod.
func deriveHasBrowser(ctx context.Context, reader workspaceGrantReader, agentID string) (bool, error) {
	perms, err := reader.ListAgentPermissions(ctx, agentID)
	if err != nil {
		return false, fmt.Errorf("derive browser: list grants: %w", err)
	}
	for _, perm := range perms {
		if perm.ResourceType != domain.ResMCP {
			continue
		}
		res, err := reader.GetResource(ctx, domain.ResMCP, perm.ResourceID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return false, fmt.Errorf("derive browser: resource %s: %w", perm.ResourceID, err)
		}
		if res.Status == domain.ResourceActive && egresspolicy.IsBrowserConfig(res.EndpointConfig) {
			return true, nil
		}
	}
	return false, nil
}

// deriveBrowserPod reports whether the agent's CR asks for a browser pod:
// per-agent mode is on and the agent has a browser. The mode is read from
// platform_settings at apply time, never from this replica's env, so every
// replica writes the same answer during a CP rollout that flips the flag
// (S-375 review). A failed read retries the event rather than flip the pod.
func deriveBrowserPod(ctx context.Context, store storage.KubernetesOutboxStore, reader workspaceGrantReader, agentID string) (bool, error) {
	settings, ok := store.(platformSettingReader)
	if !ok {
		return false, nil
	}
	raw, found, err := settings.GetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied)
	if err != nil {
		return false, fmt.Errorf("derive browser: read mode: %w", err)
	}
	if !found || strings.TrimSpace(raw) != "true" {
		return false, nil
	}
	return deriveHasBrowser(ctx, reader, agentID)
}

// aiModelResolver resolves bound AI Model ids to their registry rows.
// Both the memory and Postgres stores satisfy this; the outbox worker uses
// it to derive the gateway-routable model names for the Agent CR (WP5).
type aiModelResolver interface {
	GetAIModel(ctx context.Context, id string) (*domain.AIModel, error)
}

// platformSettingReader reads platform-admin key/value settings (S-183).
// Both stores satisfy it.
type platformSettingReader interface {
	GetPlatformSetting(ctx context.Context, key string) (string, bool, error)
}

// defaultIdleScaleToZeroSeconds is the last-resort fallback when neither
// the agent override nor the platform setting is usable (S-183: 15 min).
const defaultIdleScaleToZeroSeconds = 900

// deriveEffectiveIdleTimeout resolves the idle timeout written into the
// Agent CR (S-183). Precedence: explicit per-agent override (>0) wins;
// otherwise the platform setting (changed live by platform admins from
// the Settings screen) applies; anything unreadable/invalid falls back to
// the 15-minute default. A settings read failure must not block the CR
// sync — same posture as deriveBindingModelNames.
func deriveEffectiveIdleTimeout(ctx context.Context, store storage.KubernetesOutboxStore, agentSeconds int) int {
	if agentSeconds > 0 {
		return agentSeconds
	}
	reader, ok := store.(platformSettingReader)
	if !ok {
		return defaultIdleScaleToZeroSeconds
	}
	raw, found, err := reader.GetPlatformSetting(ctx, domain.PlatformSettingIdleScaleToZeroSeconds)
	if err != nil {
		slog.Warn("cannot read platform idle scale-to-zero setting; using fallback",
			"fallback_seconds", defaultIdleScaleToZeroSeconds, "error", err)
		return defaultIdleScaleToZeroSeconds
	}
	if !found {
		return defaultIdleScaleToZeroSeconds
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds <= 0 {
		slog.Warn("platform idle scale-to-zero setting is not a positive int; using fallback",
			"raw", raw, "fallback_seconds", defaultIdleScaleToZeroSeconds)
		return defaultIdleScaleToZeroSeconds
	}
	return seconds
}

// deriveBindingModelNames resolves the agent's primary/fallback AI Model
// ids into model names on the CR payload. Unresolvable ids are logged and
// left empty — since the WP8 step-4 cutover the CR writer no longer falls
// back to the legacy free-text default_model, so an unresolvable binding
// surfaces as an empty defaultModel (runtime: "SKQUAD_DEFAULT_MODEL is
// required") rather than silently serving stale config. One stale binding
// still must not block the whole CR sync (same posture as
// deriveWorkspaceSecrets).
func deriveBindingModelNames(ctx context.Context, resolver aiModelResolver, agent *domain.Agent) {
	if resolver == nil {
		return
	}
	if id := strings.TrimSpace(agent.AIModelID); id != "" {
		model, err := resolver.GetAIModel(ctx, id)
		if err != nil {
			slog.Warn("cannot resolve bound primary AI model; CR defaultModel left empty",
				"agent", agent.ID, "ai_model_id", id, "error", err)
		} else {
			agent.AIModelName = model.ModelName
			agent.ModelThinkingLevels = model.ThinkingLevels
		}
	}
	if id := strings.TrimSpace(agent.FallbackAIModelID); id != "" {
		model, err := resolver.GetAIModel(ctx, id)
		if err != nil {
			slog.Warn("cannot resolve bound fallback AI model; fallbackAiModelId carries no name",
				"agent", agent.ID, "fallback_ai_model_id", id, "error", err)
		} else {
			agent.FallbackAIModelName = model.ModelName
		}
	}
}

func applyOutboxEvent(ctx context.Context, store storage.KubernetesOutboxStore, writer outboxWriter, event *domain.KubernetesOutboxEvent) error {
	var payload domain.KubernetesOutboxPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return fmt.Errorf("decode outbox payload: %w", err)
	}
	switch event.Operation {
	case domain.KubernetesOpUpsertSquad:
		if payload.Squad == nil {
			return fmt.Errorf("outbox event %s missing squad payload", event.ID)
		}
		return applyUpsertGuarded(ctx, store, domain.KubernetesAggregateSquad, payload.Squad.ID,
			func() error { return writer.UpsertSquad(ctx, payload.Squad) },
			func() error { return writer.DeleteSquad(ctx, payload.Squad) })
	case domain.KubernetesOpDeleteSquad:
		if payload.Squad == nil {
			return fmt.Errorf("outbox event %s missing squad payload", event.ID)
		}
		return writer.DeleteSquad(ctx, payload.Squad)
	case domain.KubernetesOpUpsertAgent:
		if payload.Agent == nil {
			return fmt.Errorf("outbox event %s missing agent payload", event.ID)
		}
		return applyUpsertGuarded(ctx, store, domain.KubernetesAggregateAgent, payload.Agent.ID,
			func() error { return upsertAgentFromOutbox(ctx, store, writer, &payload, event.CreatedAt) },
			func() error { return writer.DeleteAgent(ctx, payload.Agent) })
	case domain.KubernetesOpDeleteAgent:
		if payload.Agent == nil {
			return fmt.Errorf("outbox event %s missing agent payload", event.ID)
		}
		return writer.DeleteAgent(ctx, payload.Agent)
	default:
		return fmt.Errorf("unknown kubernetes outbox operation %q", event.Operation)
	}
}

// aggregateLiveness reports whether a squad or agent row still exists.
// Both the memory and Postgres stores satisfy it.
type aggregateLiveness interface {
	GetSquad(ctx context.Context, id string) (*domain.Squad, error)
	GetAgent(ctx context.Context, id string) (*domain.Agent, error)
}

// aggregateGone reports whether the squad or agent row is gone. Only
// storage.ErrNotFound counts as gone: any other error is returned so the
// event is retried, never turned into a delete. A store without lookups
// (none today) is treated as live, which is the old behaviour.
func aggregateGone(ctx context.Context, store storage.KubernetesOutboxStore, aggregate, id string) (bool, error) {
	live, ok := store.(aggregateLiveness)
	if !ok {
		return false, nil
	}
	var err error
	switch aggregate {
	case domain.KubernetesAggregateSquad:
		_, err = live.GetSquad(ctx, id)
	case domain.KubernetesAggregateAgent:
		_, err = live.GetAgent(ctx, id)
	default:
		return false, fmt.Errorf("unknown outbox aggregate %q", aggregate)
	}
	if err == nil {
		return false, nil
	}
	if errors.Is(err, storage.ErrNotFound) {
		return true, nil
	}
	return false, fmt.Errorf("check %s %s still exists: %w", aggregate, id, err)
}

// applyUpsertGuarded applies an upsert only while its row exists (S-377).
//
// Squad and agent ids are never reused, so an upsert for a row that is
// gone is stale: it was enqueued before (or raced) the delete. Applying it
// would server-side-apply the CR back into existence after its delete ran
// and leave an orphan the operator reconciles forever. So:
//   - before the write: row gone → apply the delete instead;
//   - after the write: row gone → the delete committed while we wrote,
//     and its delete_* event may already have run, so delete again.
//
// The second check closes the race without locks: if the delete commits
// after it, its delete_* event was committed after our write landed and
// the worker applies it later. Deletes treat a missing CR as success.
//
// Any error after the first check is returned so the event is retried.
// If a delete coalesced this event while it was in flight, the store
// still revives it on failure (MarkKubernetesOutboxFailed), because the
// aggregate has a delete event; the retry's first check then applies the
// delete.
func applyUpsertGuarded(ctx context.Context, store storage.KubernetesOutboxStore, aggregate, id string, upsert, del func() error) error {
	gone, err := aggregateGone(ctx, store, aggregate, id)
	if err != nil {
		return err
	}
	if !gone {
		upsertErr := upsert()
		// Check again even when the write failed: a write can land and
		// still report an error (e.g. a timeout after the apiserver
		// committed it).
		gone, err = aggregateGone(ctx, store, aggregate, id)
		if err != nil {
			if upsertErr != nil {
				return upsertErr
			}
			return err
		}
		if !gone {
			return upsertErr
		}
	}
	slog.Warn("outbox upsert for a deleted aggregate; applying delete instead",
		"aggregate", aggregate, "id", id)
	metrics.OutboxStaleUpsertsConverted.WithLabelValues(aggregate).Inc()
	return del()
}

// upsertAgentFromOutbox enriches the agent payload with workspace grant
// secrets and bound model names before writing the CR. Extracted from
// applyOutboxEvent for cognitive complexity (S-126 / S3776).
func upsertAgentFromOutbox(ctx context.Context, store storage.KubernetesOutboxStore, writer outboxWriter, payload *domain.KubernetesOutboxPayload, eventCreatedAt time.Time) error {
	// S-375: write the live agent row, not the enqueue-time snapshot. A
	// fan-out (grant, resource or mode change) that read the agent before
	// a newer status change committed would otherwise supersede that
	// event with stale state (desiredActive=false mid-turn). A row deleted
	// meanwhile keeps the snapshot: applyUpsertGuarded turns it into a
	// delete.
	if live, ok := store.(aggregateLiveness); ok {
		current, err := live.GetAgent(ctx, payload.Agent.ID)
		switch {
		case err == nil:
			payload.Agent = current
		case errors.Is(err, storage.ErrNotFound):
		default:
			return fmt.Errorf("read live agent %s: %w", payload.Agent.ID, err)
		}
	}
	if reader, ok := store.(workspaceGrantReader); ok {
		secrets, err := deriveWorkspaceSecrets(ctx, reader, payload.Agent)
		if err != nil {
			return err
		}
		payload.Agent.WorkspaceSecrets = secrets
		browserPod, err := deriveBrowserPod(ctx, store, reader, payload.Agent.ID)
		if err != nil {
			return err
		}
		payload.Agent.BrowserPod = browserPod
	}
	if resolver, ok := store.(aiModelResolver); ok {
		deriveBindingModelNames(ctx, resolver, payload.Agent)
	}
	// S-183: the effective idle timeout is resolved at CR-apply time so a
	// platform-admin setting change reaches every agent through the mirror
	// fan-out without redeploying Helm. 0 on the agent means "follow the
	// platform setting".
	payload.Agent.IdleTimeoutSec = deriveEffectiveIdleTimeout(ctx, store, payload.Agent.IdleTimeoutSec)
	// S-203 WP3 / S-319 (WI-2, fail closed): a budget-blocked owner's
	// agents get a zero idle timeout so the operator scales the pod to
	// zero the moment desiredActive goes false (end of turn) instead of
	// holding it idle-warm. A failed block check ALSO zeroes the timeout:
	// this is a money control and must not fail open. Zeroing cannot
	// interrupt a running turn — the operator's desiredReplicas() returns
	// 1 whenever Spec.DesiredActive is true, BEFORE any idle-timeout
	// logic runs, so a zero timeout only affects pods whose agent is
	// already inactive (worst case: an idle pod stays scaled down and
	// cold-starts later; never a killed mid-turn pod).
	if checker, ok := store.(budgetBlockChecker); ok {
		blocked, err := checker.IsAgentBudgetBlocked(ctx, payload.Agent.ID, time.Now().UTC().Format("2006-01"))
		if err != nil {
			slog.Warn("budget enforcement: block check failed; failing closed with zero idle timeout",
				"agent", payload.Agent.ID, "error", err)
			// S-321 / WI-9: CR-sync fail-closed site. Sustained
			// non-zero here means the mirror cannot verify budgets.
			metrics.BudgetCheckErrors.WithLabelValues("crsync").Inc()
			payload.Agent.IdleTimeoutSec = 0
		} else if blocked {
			payload.Agent.IdleTimeoutSec = 0
		}
	}
	// S-452: carry this event's insert time into the CR writer so the Agent
	// CR can mirror it as skquad.io/wake-requested-at — the operator's
	// scale-decision line derives insert->decision latency from it.
	if !eventCreatedAt.IsZero() {
		utc := eventCreatedAt.UTC()
		payload.Agent.WakeRequestedAt = &utc
	}
	return writer.UpsertAgent(ctx, payload.Agent, payload.Identity)
}

// budgetBlockChecker resolves the S-203 WP3 owner-block state for an
// agent at CR-apply time. Satisfied by stores implementing
// storage.BudgetEnforcementStore.
type budgetBlockChecker interface {
	IsAgentBudgetBlocked(ctx context.Context, agentID, period string) (bool, error)
}

func retryDelay(attempts int) time.Duration {
	delay := defaultOutboxRetry
	for i := 0; i < attempts; i++ {
		delay *= 2
		if delay >= 5*time.Minute {
			return 5 * time.Minute
		}
	}
	return delay
}
