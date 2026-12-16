// Package main is the entrypoint for the skquad control-plane API server.
//
// It serves the REST API (see docs/api-design.md), performs OIDC authN and
// user RBAC, and creates the Squad/Agent custom resources that the operator
// reconciles.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
	// MIG-9: embed the IANA tz database so timezone-aware cron schedules
	// (time.LoadLocation) work in the distless/scratch image, which ships
	// no /usr/share/zoneinfo. Without this, every scheduled job with a
	// timezone is rejected: "unknown time zone Australia/Adelaide".
	_ "time/tzdata"

	"github.com/rossbrigoli/skquad/control-plane/internal/auth"
	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/httpapi"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// readHeaderTimeout bounds how long a client may take to send request
// headers (S-359 PR-1).
const readHeaderTimeout = 10 * time.Second

func main() {
	cfg, err := config.Load()
	if err != nil {
		// Fail closed (S-361): an unset or unknown SKQUAD_AUTH_MODE lands
		// here, and so does every other invalid setting.
		slog.Error("load config: refusing to start", "error", err)
		os.Exit(1)
	}
	for _, msg := range cfg.DevAuthWarnings() {
		slog.Warn(msg, "auth_mode", cfg.AuthMode, "dev_auth_allow_remote", cfg.DevAuthAllowRemote)
	}

	store, closeStore := openStore(cfg)
	defer closeStore()

	oidcAuth := setupOIDC(cfg)
	crWriter := setupCRWriter(cfg, store)

	// The execution reaper runs on every store (dev parity) and on every
	// replica: its store update is conditional and idempotent.
	go httpapi.RunExecutionReaper(context.Background(), store, cfg.ReaperInterval, cfg.ReaperGrace, cfg.ToolEventsEnabled)
	slog.Info("started task execution reaper", "interval", cfg.ReaperInterval, "grace", cfg.ReaperGrace,
		"tool_events_enabled", cfg.ToolEventsEnabled, "tool_events_exec_fail_closed", cfg.ToolEventsExecFailClosed)

	// S-173: consult timeout/SLA. Posts synthetic consult_timeout replies
	// for agent consults that went unanswered past their deadline. Idempotent
	// per consult, safe on every replica.
	go httpapi.RunConsultTimeoutSweeper(context.Background(), store, cfg.ConsultSweepInterval)
	slog.Info("started consult timeout sweeper", "interval", cfg.ConsultSweepInterval, "default_deadline", cfg.ConsultTimeout)

	// S-197: stuck-task scanner. Alerts squad owners when an in-progress
	// task shows no thread activity and no heartbeat progress for the
	// threshold (default 24h). Deduped per task via the notifications
	// table; safe on every replica.
	go httpapi.RunStuckTaskScanner(context.Background(), store, cfg.StuckScanInterval, cfg.TaskStuckThreshold)
	slog.Info("started stuck task scanner", "interval", cfg.StuckScanInterval, "threshold", cfg.TaskStuckThreshold)

	// TG-5 slice B2b: MCP upstream drift scanner. Re-enumerates every
	// active mcp resource through the tool gateway (default hourly) and
	// files admin review events on change. Gated internally on the
	// CP→gateway enumerate path + secret store being configured; a
	// no-op otherwise.
	httpapi.StartMCPDriftScanner(context.Background(), store, cfg)
	// S-381: list resources whose auth_ref the CP no longer resolves.
	go httpapi.WarnUnmanagedAuthRefs(context.Background(), store, cfg)

	// S-198: notification retention sweep. Purges READ notifications
	// older than the retention window (default 90 days) plus the
	// 'inbox.deleted' audit rows written by the inbox delete endpoint.
	// Unread notifications and inbox messages are never auto-removed
	// (S-193). Idempotent; safe on every replica.
	go httpapi.RunNotificationRetention(context.Background(), store, cfg.NotificationSweepInterval, cfg.NotificationRetention)
	slog.Info("started notification retention sweep", "interval", cfg.NotificationSweepInterval, "retention", cfg.NotificationRetention)
	// S-432: outbox retention sweep. Prunes applied upsert events the
	// code no longer reads (keeps pending/failed, delete_* and the newest
	// applied upsert per aggregate). Idempotent; safe on every replica.
	go httpapi.RunOutboxRetention(context.Background(), store, cfg.OutboxSweepInterval, cfg.OutboxRetention)
	slog.Info("started outbox retention sweep", "interval", cfg.OutboxSweepInterval, "retention", cfg.OutboxRetention)

	// S-281: scheduled-job (cron) scheduler. Claims due jobs atomically
	// (SKIP LOCKED) and fires them through the canonical agent-run path
	// (materialized task + busy mirror). Safe on every replica; the
	// claim guarantees a job fires once per due instant per claimant.
	go httpapi.RunScheduledJobScheduler(context.Background(), store, httpapi.DefaultScheduledJobTick)
	slog.Info("started scheduled job scheduler", "interval", httpapi.DefaultScheduledJobTick)
	// S-330: wait_for poller. Claims due waits atomically and performs
	// the outbound HTTPS check + condition eval in code (no LLM),
	// waking the owner exactly once on match or deadline.
	go httpapi.RunWaitPoller(context.Background(), store, httpapi.DefaultWaitPollTick)
	slog.Info("started wait_for poller", "interval", httpapi.DefaultWaitPollTick)

	providerKeys := setupProviderKeys(cfg, store)

	handlers := httpapi.NewHandlersWithGrantLinting(cfg, store, oidcAuth, crWriter, providerKeys)
	// S-212: ensure the embedder model is registered in the LiteLLM
	// gateway (idempotent; retries in the background while the gateway
	// boots). No-op unless memory embeddings are enabled.
	httpapi.RegisterEmbedderGatewayModel(context.Background(), cfg)

	// S-359 (ADR-0021): three listeners. Public: /healthz and /api/v1/*;
	// internal: /internal/v1/* (workload identity); metrics: /metrics.
	servers, err := bindAll([]listener{
		{name: "public", addr: cfg.Addr, handler: handlers.Public},
		{name: "internal", addr: cfg.InternalAddr, handler: handlers.Internal},
		{name: "metrics", addr: cfg.MetricsAddr, handler: handlers.Metrics},
	})
	if err != nil {
		slog.Error("bind listeners", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	slog.Info("starting skquad control-plane API", "addr", cfg.Addr, "internal_addr", cfg.InternalAddr,
		"metrics_addr", cfg.MetricsAddr, "auth_mode", cfg.AuthMode)
	if err := serveAll(ctx, servers, shutdownTimeout); err != nil {
		slog.Error("serve api", "error", err)
		stop()
		closeStore()
		os.Exit(1)
	}
}

// openStore returns the configured message store (in-memory for dev, or
// Postgres when SKQUAD_DATABASE_URL is set) plus its release function.
func openStore(cfg *config.Config) (httpapi.Store, func()) {
	if cfg.DatabaseURL == "" {
		slog.Info("using in-memory control-plane store")
		mem := storage.NewMemoryStore()
		// Migration 0090's row: exec confirmations hang off it (ADR-0028).
		_ = mem.SeedSystemExec(context.Background())
		return mem, func() {
			// Intentionally empty: the in-memory store holds no external
			// resources, so there is nothing to release on shutdown.
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pgStore, err := storage.NewPostgresStore(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("connect postgres store", "error", err)
		os.Exit(1)
	}
	slog.Info("using postgres control-plane store")
	metrics.RegisterDBPool(metrics.Registry, func() metrics.DBPoolStats {
		st := pgStore.PoolStat()
		return metrics.DBPoolStats{
			Acquired: st.AcquiredConns(), Idle: st.IdleConns(), Max: st.MaxConns(),
			Acquires: st.AcquireCount(), EmptyAcquires: st.EmptyAcquireCount(), AcquireWait: st.AcquireDuration(),
		}
	})
	return pgStore, pgStore.Close
}

// setupOIDC builds the OIDC authenticator when auth mode is OIDC,
// otherwise returns nil (dev/no-auth mode).
func setupOIDC(cfg *config.Config) httpapi.OIDCAuthenticator {
	if cfg.AuthMode != config.AuthOIDC {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	authenticator, err := auth.NewOIDCAuthenticator(ctx, cfg.IssuerURL, cfg.Audience)
	if err != nil {
		slog.Error("configure oidc auth", "error", err)
		os.Exit(1)
	}
	return authenticator
}

// setupCRWriter builds the Kubernetes CR writer when K8s is enabled and
// starts the outbox worker when the store supports it.
func setupCRWriter(cfg *config.Config, store httpapi.Store) httpapi.CRWriter {
	if !cfg.K8sEnabled {
		return nil
	}
	writer, err := kube.NewCRWriter(cfg)
	if err != nil {
		slog.Error("configure kubernetes CR writer", "error", err)
		os.Exit(1)
	}
	if outboxStore, ok := store.(storage.KubernetesOutboxStore); ok {
		go kube.RunOutboxWorker(context.Background(), outboxStore, writer)
		slog.Info("started kubernetes outbox worker")
	}
	syncBrowserMode(cfg, store)
	slog.Info("using kubernetes CR writer", "namespace", cfg.K8sNamespace, "group_version", cfg.K8sGroupVersion)
	return writer
}

// syncBrowserMode applies SKQUAD_BROWSER_PER_AGENT to the stored browser
// mode and re-syncs the Agent CRs when needed (S-375). It runs in the
// background and retries until it succeeds: the outbox worker follows the
// stored mode, so one failed attempt must not leave the old mode in force.
func syncBrowserMode(cfg *config.Config, store httpapi.Store) {
	modeStore, ok := store.(interface {
		storage.PlatformSettingsStore
		storage.AgentMirrorQueue
	})
	if !ok {
		return
	}
	go kube.RunBrowserModeSync(context.Background(), modeStore, cfg.BrowserPerAgent)
}

// setupProviderKeys builds the managed provider-key secret store when K8s
// is enabled and wraps any pre-existing literal keys (S-155).
func setupProviderKeys(cfg *config.Config, store httpapi.Store) httpapi.ProviderKeyStore {
	if !cfg.K8sEnabled {
		return nil
	}
	keys, err := kube.NewSecretStore(cfg)
	if err != nil {
		slog.Error("configure provider key secret store", "error", err)
		os.Exit(1)
	}
	// S-155: wrap any pre-existing literal provider keys into managed
	// Secrets before serving.
	if wrapped, err := httpapi.MigrateLegacyProviderKeys(context.Background(), store, keys); err != nil {
		slog.Error("provider key migration", "error", err)
	} else if wrapped > 0 {
		slog.Info("wrapped legacy literal provider keys into managed Secrets", "count", wrapped)
	}
	return keys
}
