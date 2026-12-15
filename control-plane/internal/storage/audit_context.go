package storage

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// Pending-audit context (S-86): a handler declares the audit entries that
// MUST commit together with the next state mutation by attaching them to the
// context. Mutating store methods drain the list inside their transaction,
// so a committed mutation always carries its audit record and a failed
// audit write rolls the mutation back. Best-effort post-hoc auditing is no
// longer acceptable for significant state changes.

type pendingAuditKey struct{}

// PendingAudits is a drainable, goroutine-safe audit queue carried in the
// context. Drain semantics prevent a second mutation in the same request
// from re-recording the same entries.
type PendingAudits struct {
	mu      sync.Mutex
	entries []*domain.AuditEntry
}

// WithPendingAudit returns a derived context whose next drained mutation
// must persist the given audit entries in the same transaction.
func WithPendingAudit(ctx context.Context, entries ...*domain.AuditEntry) context.Context {
	kept := make([]*domain.AuditEntry, 0, len(entries))
	for _, e := range entries {
		if e != nil {
			kept = append(kept, e)
		}
	}
	return context.WithValue(ctx, pendingAuditKey{}, &PendingAudits{entries: kept})
}

// DrainPendingAudits removes and returns the pending audit entries.
// Called by mutating store methods inside their transaction/lock.
func DrainPendingAudits(ctx context.Context) []*domain.AuditEntry {
	list, ok := ctx.Value(pendingAuditKey{}).(*PendingAudits)
	if !ok || list == nil {
		return nil
	}
	list.mu.Lock()
	defer list.mu.Unlock()
	out := list.entries
	list.entries = nil
	return out
}

// HasPendingAudits reports whether ctx carries audit entries that the next
// drained mutation must write (S-456).
func HasPendingAudits(ctx context.Context) bool {
	list, ok := ctx.Value(pendingAuditKey{}).(*PendingAudits)
	if !ok || list == nil {
		return false
	}
	list.mu.Lock()
	defer list.mu.Unlock()
	return len(list.entries) > 0
}

// annotatePendingAudits adds key=value to the metadata of every pending
// entry (S-456). A store calls it inside its transaction when the handler
// could not know the value in advance, such as the id of an upserted row.
// Metadata that is not a JSON object is left as it is.
func annotatePendingAudits(ctx context.Context, key string, value any) {
	list, ok := ctx.Value(pendingAuditKey{}).(*PendingAudits)
	if !ok || list == nil {
		return
	}
	list.mu.Lock()
	defer list.mu.Unlock()
	for _, e := range list.entries {
		md := map[string]any{}
		if len(e.Metadata) > 0 {
			if err := json.Unmarshal(e.Metadata, &md); err != nil {
				continue
			}
		}
		md[key] = value
		if b, err := json.Marshal(md); err == nil {
			e.Metadata = b
		}
	}
}

// NewAuditEntry is a small builder so httpapi call sites stay readable.
func NewAuditEntry(actorType, actorID, action, resourceType, resourceID, squadID string, metadata []byte) *domain.AuditEntry {
	if len(metadata) == 0 {
		metadata = []byte(`{}`)
	}
	return &domain.AuditEntry{
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		SquadID:      squadID,
		Metadata:     metadata,
	}
}
