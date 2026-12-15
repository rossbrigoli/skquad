package domain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	idA = "11111111-1111-1111-1111-111111111111"
	idB = "22222222-2222-2222-2222-222222222222"
	idC = "33333333-3333-3333-3333-333333333333"
)

func TestS461ValidateCompactionOps(t *testing.T) {
	ok := []MemoryCompactionOp{
		{Kind: CompactionOpDrop, IDs: []string{idA}, Reason: "stale"},
		{Kind: CompactionOpMerge, IDs: []string{idB, idC}, Content: "merged"},
	}
	require.NoError(t, ValidateCompactionOps(ok, nil, 100))
	require.NoError(t, ValidateCompactionOps(nil, nil, 100))

	many := make([]MemoryCompactionOp, CompactionBatchSize+1)
	sources := make([]string, CompactionMaxMergeSources+1)
	for i := range sources {
		sources[i] = strings.Replace(idA, "1", string(rune('a'+i%6)), 1)
	}
	bad := map[string][]MemoryCompactionOp{
		"too many ops":       many,
		"drop without ids":   {{Kind: CompactionOpDrop}},
		"drop with content":  {{Kind: CompactionOpDrop, IDs: []string{idA}, Content: "x"}},
		"merge of one":       {{Kind: CompactionOpMerge, IDs: []string{idA}, Content: "x"}},
		"merge of too many":  {{Kind: CompactionOpMerge, IDs: sources, Content: "x"}},
		"merge without text": {{Kind: CompactionOpMerge, IDs: []string{idA, idB}, Content: " "}},
		"merge too long":     {{Kind: CompactionOpMerge, IDs: []string{idA, idB}, Content: strings.Repeat("é", 101)}},
		"unknown kind":       {{Kind: "rewrite", IDs: []string{idA}}},
		"long reason":        {{Kind: CompactionOpDrop, IDs: []string{idA}, Reason: strings.Repeat("r", CompactionMaxReasonChars+1)}},
		"not an id":          {{Kind: CompactionOpDrop, IDs: []string{"nope"}}},
		"bad id shape":       {{Kind: CompactionOpDrop, IDs: []string{"11111111x1111-1111-1111-111111111111"}}},
		"bad hex":            {{Kind: CompactionOpDrop, IDs: []string{"g1111111-1111-1111-1111-111111111111"}}},
		"twice in batch":     {{Kind: CompactionOpDrop, IDs: []string{idA}}, {Kind: CompactionOpDrop, IDs: []string{idA}}},
	}
	for name, ops := range bad {
		require.Error(t, ValidateCompactionOps(ops, nil, 100), name)
	}
	require.Error(t, ValidateCompactionOps([]MemoryCompactionOp{{Kind: CompactionOpDrop, IDs: []string{idA}}}, map[string]bool{idA: true}, 100),
		"already in the plan")
}

func TestS461CompactionHelpers(t *testing.T) {
	require.Equal(t, 0, EstimateTokens(0))
	require.Equal(t, 1, EstimateTokens(1))
	require.Equal(t, 1, EstimateTokens(4))
	require.Equal(t, 2, EstimateTokens(5))
	require.True(t, CompactionPlanOpen(CompactionPlanning))
	require.True(t, CompactionPlanOpen(CompactionReady))
	require.False(t, CompactionPlanOpen(CompactionApplied))
	ids := CompactionOpIDs([]MemoryCompactionOp{{IDs: []string{idA, idB}}, {IDs: []string{idC}}})
	require.Equal(t, map[string]bool{idA: true, idB: true, idC: true}, ids)
}
