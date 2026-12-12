package kube

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"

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
//  2. When the last all-agents re-sync ran for another mode, it re-syncs
//     every Agent CR, so turning the flag on adds spec.browser to idle
//     agents and turning it off removes it, then records that in
//     PlatformSettingBrowserPerAgentSynced. A crash between the two
//     repeats the idempotent re-sync at the next start.
//
// A restart with an unchanged flag enqueues nothing. A first start with
// the flag off records the mode without a re-sync: no CR can carry
// spec.browser yet.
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
	if synced == want {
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
	slog.Info("browser mode changed; re-synced agent CRs", "per_agent", perAgent, "previous", synced, "agents", enqueued)
	return enqueued, nil
}
