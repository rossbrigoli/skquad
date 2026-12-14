package kube

// S-452: the wake-requested-at plumbing — the outbox worker carries the
// event's insert time onto the agent payload, and UpsertAgent mirrors it
// onto the Agent CR as skquad.io/wake-requested-at when (and only when)
// the write activates the agent, so the operator's scale-decision log line
// can report insert->decision latency.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func newWakeTestWriter(t *testing.T, gotBody *map[string]any) (*CRWriter, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(gotBody); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	writer := &CRWriter{
		baseURL:      server.URL,
		namespace:    testNamespace,
		groupVersion: testAPIVersion,
		agentImage:   runtimeImageRef,
		token:        testToken,
		client:       server.Client(),
	}
	return writer, server
}

func TestUpsertAgentStampsWakeRequestedAtWhenActive(t *testing.T) {
	t.Parallel()

	var body map[string]any
	writer, server := newWakeTestWriter(t, &body)
	defer server.Close()

	wake := time.Date(2026, 12, 14, 17, 45, 43, 565_000_000, time.UTC)
	agent := &domain.Agent{
		ID:              "agent-wake-1",
		SquadID:         testSquadName,
		Role:            "coder",
		IdleTimeoutSec:  300,
		Status:          domain.AgentBusy,
		WakeRequestedAt: &wake,
	}
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	metadata, _ := body["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	got, _ := annotations[wakeRequestedAtAnnotation].(string)
	if want := wake.Format(time.RFC3339Nano); got != want {
		t.Fatalf("%s = %q, want %q", wakeRequestedAtAnnotation, got, want)
	}
}

func TestUpsertAgentOmitsWakeAnnotationWhenInactiveOrUnstamped(t *testing.T) {
	t.Parallel()

	wake := time.Date(2026, 12, 14, 17, 45, 43, 0, time.UTC)
	tests := map[string]struct {
		status domain.AgentStatus
		stamp  *time.Time
	}{
		"inactive agent, stamped":   {status: domain.AgentIdle, stamp: &wake},
		"active agent, unstamped":   {status: domain.AgentBusy, stamp: nil},
		"inactive agent, unstamped": {status: domain.AgentIdle, stamp: nil},
	}
	for name, tc := range tests {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var body map[string]any
			writer, server := newWakeTestWriter(t, &body)
			defer server.Close()
			agent := &domain.Agent{
				ID:              "agent-wake-x",
				SquadID:         testSquadName,
				Role:            "coder",
				IdleTimeoutSec:  300,
				Status:          tc.status,
				WakeRequestedAt: tc.stamp,
			}
			if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
				t.Fatal(err)
			}
			metadata, _ := body["metadata"].(map[string]any)
			if annotations, ok := metadata["annotations"].(map[string]any); ok {
				if _, present := annotations[wakeRequestedAtAnnotation]; present {
					t.Fatalf("%s must be absent for %s", wakeRequestedAtAnnotation, name)
				}
			}
		})
	}
}

func TestUpsertAgentFromOutboxPropagatesEventInsertTime(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "wake-owner@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "Wake Squad", OwnerID: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "Waker"})
	if err != nil {
		t.Fatal(err)
	}

	writer := &captureAgentWriter{}
	insert := time.Date(2026, 12, 14, 17, 45, 40, 123_000_000, time.UTC)
	snapshot := *agent
	if err := upsertAgentFromOutbox(ctx, store, writer, &domain.KubernetesOutboxPayload{Agent: &snapshot}, insert); err != nil {
		t.Fatal(err)
	}
	if len(writer.agents) != 1 {
		t.Fatalf("writer saw %d agents, want 1", len(writer.agents))
	}
	got := writer.agents[0].WakeRequestedAt
	if got == nil || !got.Equal(insert) {
		t.Fatalf("WakeRequestedAt = %v, want %v", got, insert)
	}

	// Zero insert time (legacy rows / direct calls) leaves the field unset.
	writer2 := &captureAgentWriter{}
	snapshot2 := *agent
	if err := upsertAgentFromOutbox(ctx, store, writer2, &domain.KubernetesOutboxPayload{Agent: &snapshot2}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if writer2.agents[0].WakeRequestedAt != nil {
		t.Fatalf("WakeRequestedAt = %v, want nil for zero insert time", *writer2.agents[0].WakeRequestedAt)
	}
}
