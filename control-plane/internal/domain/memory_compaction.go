package domain

// S-461: memory maintenance ("Tidy up memory"). See migration 0088.
//
// The agent proposes; the user disposes. A plan is a list of ops:
//
//   drop  — forget one or more memories (noise, duplicates, out of date);
//   merge — replace two or more memories with one shorter entry.
//
// Nothing changes until the user applies the reviewed plan. Apply
// revalidates every op against the memories as they are then; an op whose
// sources are gone is skipped and reported, never re-planned.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Plan states.
const (
	CompactionPlanning  = "planning"
	CompactionReady     = "ready"
	CompactionApplied   = "applied"
	CompactionDiscarded = "discarded"
	CompactionExpired   = "expired"
	CompactionFailed    = "failed"
)

// Op kinds.
const (
	CompactionOpDrop  = "drop"
	CompactionOpMerge = "merge"
)

// Limits.
const (
	// CompactionPlanTTL is how long a plan waits for the user's review.
	CompactionPlanTTL = 7 * 24 * time.Hour
	// CompactionMaxOps caps one plan; an agent with thousands of
	// memories is tidied over several runs.
	CompactionMaxOps = 500
	// CompactionBatchSize is how many memories the agent reads at once
	// and the most ops one submitted batch may carry.
	CompactionBatchSize = 100
	// CompactionMaxMergeSources caps the memories one merge replaces.
	CompactionMaxMergeSources = 20
	// CompactionMaxReasonChars caps an op's reason.
	CompactionMaxReasonChars = 500
	// MemoryProvenanceCompact marks an entry written by a merge.
	MemoryProvenanceCompact = "compact"
)

// MemoryCompactionOp is one proposed change.
type MemoryCompactionOp struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	IDs     []string `json:"ids"`
	Content string   `json:"content,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

// MemoryCompactionPlan is one tidy-up of one agent's memory.
type MemoryCompactionPlan struct {
	ID            string               `json:"id"`
	AgentID       string               `json:"agent_id"`
	SquadID       string               `json:"squad_id,omitempty"`
	TaskID        string               `json:"task_id,omitempty"`
	RequestedBy   string               `json:"requested_by,omitempty"`
	Status        string               `json:"status"`
	Ops           []MemoryCompactionOp `json:"ops"`
	TokensBefore  int                  `json:"tokens_before"`
	TokensAfter   int                  `json:"tokens_after"`
	FailureReason string               `json:"failure_reason,omitempty"`
	Result        json.RawMessage      `json:"result,omitempty"`
	CreatedAt     time.Time            `json:"created_at"`
	UpdatedAt     time.Time            `json:"updated_at"`
	ExpiresAt     time.Time            `json:"expires_at"`
	AppliedAt     *time.Time           `json:"applied_at,omitempty"`
}

// CompactionPlanOpen reports whether the plan still blocks a new one.
func CompactionPlanOpen(status string) bool {
	return status == CompactionPlanning || status == CompactionReady
}

// EstimateTokens is the plan's token estimate: about four characters a
// token. The control plane has no tokenizer, so the UI says "about".
func EstimateTokens(chars int) int {
	if chars <= 0 {
		return 0
	}
	return (chars + 3) / 4
}

// ValidateCompactionOps checks one submitted batch on its own: op kinds,
// id shape and counts, merge text, reasons, and that no memory appears
// twice in the batch or in `used` (the ids of the plan's earlier ops).
// Whether the ids are this agent's memories is the store's check.
func ValidateCompactionOps(ops []MemoryCompactionOp, used map[string]bool, maxContentChars int) error {
	if len(ops) > CompactionBatchSize {
		return fmt.Errorf("a batch may carry at most %d ops", CompactionBatchSize)
	}
	seen := map[string]bool{}
	for i, op := range ops {
		if err := validateCompactionOp(op, maxContentChars); err != nil {
			return fmt.Errorf("op %d: %w", i, err)
		}
		if err := claimCompactionIDs(op.IDs, seen, used); err != nil {
			return fmt.Errorf("op %d: %w", i, err)
		}
	}
	return nil
}

// validateCompactionOp checks one op's kind, id count, text and reason.
func validateCompactionOp(op MemoryCompactionOp, maxContentChars int) error {
	var err error
	switch op.Kind {
	case CompactionOpDrop:
		err = validateCompactionDrop(op)
	case CompactionOpMerge:
		err = validateCompactionMerge(op, maxContentChars)
	default:
		err = errors.New("kind must be drop or merge")
	}
	if err != nil {
		return err
	}
	if utf8.RuneCountInString(op.Reason) > CompactionMaxReasonChars {
		return fmt.Errorf("reason is longer than %d characters", CompactionMaxReasonChars)
	}
	return nil
}

func validateCompactionDrop(op MemoryCompactionOp) error {
	if len(op.IDs) == 0 {
		return errors.New("drop needs at least one memory id")
	}
	if strings.TrimSpace(op.Content) != "" {
		return errors.New("drop takes no content")
	}
	return nil
}

func validateCompactionMerge(op MemoryCompactionOp, maxContentChars int) error {
	if len(op.IDs) < 2 {
		return errors.New("merge needs at least two memory ids")
	}
	if len(op.IDs) > CompactionMaxMergeSources {
		return fmt.Errorf("merge takes at most %d memories", CompactionMaxMergeSources)
	}
	content := strings.TrimSpace(op.Content)
	if content == "" {
		return errors.New("merge needs the merged text")
	}
	if utf8.RuneCountInString(content) > maxContentChars {
		return fmt.Errorf("merged text is longer than %d characters", maxContentChars)
	}
	return nil
}

// claimCompactionIDs checks each id's shape and that no memory is named
// twice, in this batch (seen, updated here) or in the plan so far (used).
func claimCompactionIDs(ids []string, seen, used map[string]bool) error {
	for _, id := range ids {
		if !isUUIDShape(id) {
			return fmt.Errorf("%q is not a memory id", id)
		}
		if seen[id] || used[id] {
			return fmt.Errorf("memory %s is already in this plan", id)
		}
		seen[id] = true
	}
	return nil
}

// CompactionOpIDs returns every memory id the ops touch.
func CompactionOpIDs(ops []MemoryCompactionOp) map[string]bool {
	out := map[string]bool{}
	for _, op := range ops {
		for _, id := range op.IDs {
			out[id] = true
		}
	}
	return out
}

func isUUIDShape(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}
