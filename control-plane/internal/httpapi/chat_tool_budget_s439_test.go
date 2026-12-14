package httpapi

import (
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-439: tri-state decode of the per-agent chat tool budget. Absent or
// null = no override (nil); integer 2..128 = override; anything else is
// a validation error.
func TestParseChatMaxToolStepsTriState(t *testing.T) {
	for _, raw := range []string{"", "null", " null "} {
		v, err := parseChatMaxToolSteps([]byte(raw))
		if err != nil || v != nil {
			t.Fatalf("raw=%q got (%v, %v), want (nil, nil)", raw, v, err)
		}
	}
	for _, want := range []int{2, 32, 128} {
		v, err := parseChatMaxToolSteps([]byte(itoa(want)))
		if err != nil || v == nil || *v != want {
			t.Fatalf("raw=%d got (%v, %v), want (&%d, nil)", want, v, err, want)
		}
	}
	for _, raw := range []string{"0", "1", "-3", "129", "\"8\"", "1.5", "many"} {
		if _, err := parseChatMaxToolSteps([]byte(raw)); err == nil {
			t.Fatalf("raw=%q accepted, want validation error", raw)
		}
	}
}

// S-439: PATCH semantics through applyAgentBudgetUpdates — absent leaves
// both budgets untouched, null clears, an integer sets, and a bad value
// is rejected.
func TestApplyAgentBudgetUpdatesChatSteps(t *testing.T) {
	agent := &domain.Agent{}
	if err := applyAgentBudgetUpdates(agent, updateAgentRequest{}); err != nil {
		t.Fatal(err)
	}
	if agent.ChatMaxToolSteps != nil || agent.TaskSubagentMaxTurns != nil {
		t.Fatal("absent fields must leave the overrides untouched")
	}
	if err := applyAgentBudgetUpdates(agent, updateAgentRequest{ChatMaxToolSteps: []byte("40"), TaskSubagentMaxTurns: []byte("200")}); err != nil {
		t.Fatal(err)
	}
	if agent.ChatMaxToolSteps == nil || *agent.ChatMaxToolSteps != 40 {
		t.Fatalf("chat steps = %v, want &40", agent.ChatMaxToolSteps)
	}
	if agent.TaskSubagentMaxTurns == nil || *agent.TaskSubagentMaxTurns != 200 {
		t.Fatalf("turns = %v, want &200", agent.TaskSubagentMaxTurns)
	}
	if err := applyAgentBudgetUpdates(agent, updateAgentRequest{ChatMaxToolSteps: []byte("null")}); err != nil {
		t.Fatal(err)
	}
	if agent.ChatMaxToolSteps != nil {
		t.Fatal("null must clear the chat override")
	}
	if agent.TaskSubagentMaxTurns == nil {
		t.Fatal("clearing the chat budget must not touch the turn budget")
	}
	if err := applyAgentBudgetUpdates(agent, updateAgentRequest{ChatMaxToolSteps: []byte("500")}); err == nil {
		t.Fatal("out-of-range chat steps must be rejected")
	}
	if err := applyAgentBudgetUpdates(agent, updateAgentRequest{TaskSubagentMaxTurns: []byte("0")}); err == nil {
		t.Fatal("out-of-range turn budget must be rejected")
	}
}
