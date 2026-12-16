package storage

// ADR-0029: SetSquadEgress compare-and-set and UpdateSquad keeping the
// stored egress, against Postgres (the memory store is covered by the
// httpapi handler tests).

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func operatingModelKeys(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var model map[string]json.RawMessage
	if err := json.Unmarshal(raw, &model); err != nil {
		t.Fatalf("operating model %s: %v", raw, err)
	}
	return model
}

func TestPostgresSquadEgress(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()
	empty := domain.SquadEgressETag(domain.SquadEgress{})

	f.squad.OperatingModel = json.RawMessage(`{"board":{"columns":[]}}`)
	if _, err := store.UpdateSquad(ctx, f.squad); err != nil {
		t.Fatalf("update squad: %v", err)
	}
	want := domain.SquadEgress{Hosts: []string{"pypi.org"}, Allow: []domain.EgressGrant{{CIDR: "10.0.0.0/8"}}}
	if _, err := store.SetSquadEgress(ctx, f.squad.ID, want, "stale"); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale etag: got %v, want ErrPreconditionFailed", err)
	}
	updated, err := store.SetSquadEgress(ctx, f.squad.ID, want, empty)
	if err != nil {
		t.Fatalf("set egress: %v", err)
	}
	model := operatingModelKeys(t, updated.OperatingModel)
	if _, ok := model["board"]; !ok {
		t.Fatalf("board key lost: %s", updated.OperatingModel)
	}
	got, err := domain.SquadEgressFromOperatingModel(updated.OperatingModel)
	if err != nil || domain.SquadEgressETag(got) != domain.SquadEgressETag(want) {
		t.Fatalf("stored egress %s, err %v", updated.OperatingModel, err)
	}
	if _, err := store.SetSquadEgress(ctx, f.squad.ID, want, empty); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("reused etag: got %v, want ErrPreconditionFailed", err)
	}

	// UpdateSquad keeps the stored egress, whether the body drops it or
	// sends another one.
	for _, body := range []string{`{"board":{"columns":[{"status":"todo"}]}}`, `{"egress":{"hosts":["*"]}}`} {
		f.squad.OperatingModel = json.RawMessage(body)
		after, err := store.UpdateSquad(ctx, f.squad)
		if err != nil {
			t.Fatalf("update squad: %v", err)
		}
		kept, err := domain.SquadEgressFromOperatingModel(after.OperatingModel)
		if err != nil || domain.SquadEgressETag(kept) != domain.SquadEgressETag(want) {
			t.Fatalf("body %s: egress became %s", body, after.OperatingModel)
		}
	}

	// Clearing removes the key, and UpdateSquad then adds none.
	cleared, err := store.SetSquadEgress(ctx, f.squad.ID, domain.SquadEgress{}, domain.SquadEgressETag(want))
	if err != nil {
		t.Fatalf("clear egress: %v", err)
	}
	if _, ok := operatingModelKeys(t, cleared.OperatingModel)["egress"]; ok {
		t.Fatalf("egress key kept after clearing: %s", cleared.OperatingModel)
	}
	f.squad.OperatingModel = json.RawMessage(`{"egress":{"hosts":["pypi.org"]}}`)
	after, err := store.UpdateSquad(ctx, f.squad)
	if err != nil {
		t.Fatalf("update squad: %v", err)
	}
	if _, ok := operatingModelKeys(t, after.OperatingModel)["egress"]; ok {
		t.Fatalf("UpdateSquad added egress: %s", after.OperatingModel)
	}
}
