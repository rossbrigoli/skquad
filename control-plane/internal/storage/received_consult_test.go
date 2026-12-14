package storage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// exerciseAgentReceivedConsult is the S-390 phase 2 contract of
// AgentReceivedConsult on one store: only a consult that a received from
// b, named by its id or its correlation_id, counts.
func exerciseAgentReceivedConsult(t *testing.T, store Store, squadID, a, b string) {
	t.Helper()
	ctx := context.Background()
	send := func(from, to string, typ domain.MessageType, corr string) *domain.Message {
		t.Helper()
		m, err := store.CreateMessage(ctx, &domain.Message{
			FromType: "agent", FromID: from, ToAgentID: to, SquadID: squadID,
			Type: typ, Payload: json.RawMessage(`{"message":"x"}`), Status: domain.MessagePending, CorrelationID: corr,
		})
		if err != nil {
			t.Fatalf("create message: %v", err)
		}
		return m
	}
	chain := uuid.NewString()
	plain := send(b, a, domain.MessageConsult, "")
	chained := send(b, a, domain.MessageConsult, chain)
	ping := send(b, a, domain.MessagePing, "")
	sentByA := send(a, b, domain.MessageConsult, "")

	cases := []struct {
		name       string
		agent, src string
		corr       string
		want       bool
	}{
		{"consult id", a, b, plain.ID, true},
		{"consult correlation", a, b, chain, true},
		{"chained consult id", a, b, chained.ID, true},
		{"other sender", a, a, plain.ID, false},
		{"not a consult", a, b, ping.ID, false},
		{"sent, not received", b, a, plain.ID, false},
		{"the sender of a consult", a, b, sentByA.ID, false},
		{"unknown id", a, b, uuid.NewString(), false},
	}
	for _, c := range cases {
		got, err := store.AgentReceivedConsult(ctx, c.agent, c.src, c.corr)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if _, err := store.AgentReceivedConsult(ctx, a, b, " "); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("blank correlation err = %v, want ErrInvalidInput", err)
	}
}

func TestMemoryAgentReceivedConsult(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	ctx := context.Background()
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "consults", OwnerID: uuid.NewString(), Status: domain.SquadActive})
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "a", Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "b", Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	exerciseAgentReceivedConsult(t, store, squad.ID, a.ID, b.ID)
}

func TestPostgresAgentReceivedConsult(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	b, err := store.CreateAgent(context.Background(), &domain.Agent{SquadID: fx.squad.ID, Name: "peer-" + uuid.NewString()[:8], Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	exerciseAgentReceivedConsult(t, store, fx.squad.ID, fx.agent.ID, b.ID)
}
