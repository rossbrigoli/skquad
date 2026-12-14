package httpapi

// S-432: outbox retention sweep. Applied upsert events used to stay in
// kubernetes_outbox forever (4.4M rows / 14 GB on the test cluster).
// This sweep deletes, in batches, the applied upserts older than the
// retention window that the code no longer reads; see
// storage.PruneKubernetesOutbox for what is kept. Pattern follows
// RunNotificationRetention: a goroutine started from main, with the
// deterministic core exported for tests. Safe on every replica: the
// delete is idempotent.

import (
	"context"
	"log/slog"
	"time"
)

const (
	outboxPruneBatch = 1000
	// outboxPruneMaxBatches caps one sweep, so a large backlog drains over
	// several sweeps instead of one long burst of deletes.
	outboxPruneMaxBatches = 50
)

// RunOutboxRetention sweeps every interval, pruning applied outbox
// events older than retention. Failures are logged and never fatal.
func RunOutboxRetention(ctx context.Context, store Store, interval, retention time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	if retention <= 0 {
		retention = 24 * time.Hour
	}
	sweep := func() {
		n, err := PruneOutboxOnce(ctx, store, time.Now().UTC().Add(-retention))
		if err != nil {
			slog.Warn("outbox retention sweep failed", "error", err, "deleted", n)
			return
		}
		if n > 0 {
			slog.Info("outbox retention pruned", "deleted", n, "retention", retention)
		}
	}
	sweep()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// PruneOutboxOnce deletes prunable outbox events older than cutoff, one
// batch at a time, up to outboxPruneMaxBatches. It returns rows deleted.
func PruneOutboxOnce(ctx context.Context, store Store, cutoff time.Time) (int, error) {
	total := 0
	for i := 0; i < outboxPruneMaxBatches; i++ {
		n, err := store.PruneKubernetesOutbox(ctx, cutoff, outboxPruneBatch)
		total += n
		if err != nil {
			return total, err
		}
		if n < outboxPruneBatch || ctx.Err() != nil {
			break
		}
	}
	return total, nil
}
