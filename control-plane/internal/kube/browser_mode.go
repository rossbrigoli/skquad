package kube

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// browserModeStore is what SyncBrowserMode needs; the memory and Postgres
// stores satisfy it.
type browserModeStore interface {
	storage.PlatformSettingsStore
	storage.AgentMirrorQueue
}

const browserModeActor = "system:browser-mode"

// SyncBrowserMode applies SKQUAD_BROWSER_PER_AGENT at CP startup (S-375,
// docs/browser-per-agent.md §3.1).
//
//  1. It records the mode in PlatformSettingBrowserPerAgentApplied. The
//     outbox worker reads that setting, not its env, when it writes an
//     Agent CR, so replicas of either config agree once one has started.
//  2. It re-syncs every Agent CR when the last all-agents re-sync ran for
//     another mode (turning the flag on adds spec.browser to idle agents,
//     turning it off removes it), and at every start while the mode is
//     on: a CP image older than S-375, run during a rollback, rewrites
//     CRs without spec.browser and never touches these settings. It then
//     records the mode in PlatformSettingBrowserPerAgentSynced. A crash
//     between the two repeats the idempotent re-sync at the next start.
//
// With the flag off, a restart enqueues nothing once the off mode is
// synced. A first start with the flag off records the mode without a
// re-sync: no CR can carry spec.browser yet.
func SyncBrowserMode(ctx context.Context, store browserModeStore, perAgent bool) (int, error) {
	want := strconv.FormatBool(perAgent)
	applied, _, err := store.GetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied)
	if err != nil {
		return 0, fmt.Errorf("browser mode: read applied mode: %w", err)
	}
	if applied != want {
		if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied, want, browserModeActor); err != nil {
			return 0, fmt.Errorf("browser mode: record applied mode: %w", err)
		}
	}
	synced, syncedFound, err := store.GetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentSynced)
	if err != nil {
		return 0, fmt.Errorf("browser mode: read synced mode: %w", err)
	}
	if synced == want && !perAgent {
		return 0, nil
	}
	enqueued := 0
	if syncedFound || perAgent {
		enqueued, err = store.EnqueueAllAgentUpserts(ctx)
		if err != nil {
			return 0, fmt.Errorf("browser mode: enqueue agent upserts: %w", err)
		}
	}
	if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentSynced, want, browserModeActor); err != nil {
		return enqueued, fmt.Errorf("browser mode: record synced mode: %w", err)
	}
	slog.Info("browser mode applied; re-synced agent CRs", "per_agent", perAgent, "previous", synced, "agents", enqueued)
	return enqueued, nil
}

// RunBrowserModeSync calls SyncBrowserMode until it succeeds, with
// backoff. The outbox worker follows the stored mode, so a sync that
// failed once at startup must not leave the old mode in force until the
// next restart.
func RunBrowserModeSync(ctx context.Context, store browserModeStore, perAgent bool) {
	delay := time.Second
	for {
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := SyncBrowserMode(callCtx, store, perAgent)
		cancel()
		if err == nil {
			return
		}
		slog.Error("sync browser mode; retrying", "error", err, "retry_in", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay < time.Minute {
			delay *= 2
		}
	}
}
