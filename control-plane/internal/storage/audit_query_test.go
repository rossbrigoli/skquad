// S-402: QueryAudit contract, run against the memory store and (when
// SKQUAD_TEST_DATABASE_URL is set) a throwaway Postgres database, so the
// two WHERE implementations stay identical.

package storage

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type auditQueryStore interface {
	RecordAudit(ctx context.Context, a *domain.AuditEntry) error
	QueryAudit(ctx context.Context, q AuditQuery) ([]*domain.AuditEntry, error)
}

func TestMemoryQueryAudit(t *testing.T) {
	t.Parallel()
	runAuditQueryContract(t, NewMemoryStore())
}

func TestPostgresQueryAudit(t *testing.T) {
	baseDSN := os.Getenv("SKQUAD_TEST_DATABASE_URL")
	if baseDSN == "" {
		baseDSN = os.Getenv("DATABASE_URL")
	}
	if baseDSN == "" {
		t.Skip("SKQUAD_TEST_DATABASE_URL (or DATABASE_URL) is required for Postgres store tests")
	}
	dsn := createThrowawayDB(t, baseDSN)
	t.Cleanup(func() { dropThrowawayDB(baseDSN, dsn) })
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	store, err := NewPostgresStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	runAuditQueryContract(t, store)
}

func runAuditQueryContract(t *testing.T, store auditQueryStore) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	squadA, squadB := uuid.NewString(), uuid.NewString()
	agent, user, task, res := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	seed := []*domain.AuditEntry{
		{ActorType: "agent", ActorID: agent, Action: "task.claim", ResourceType: "task", ResourceID: task, SquadID: squadA},
		{ActorType: "user", ActorID: user, Action: "agent_permissions.set", ResourceType: "agent", ResourceID: agent, SquadID: squadA},
		{ActorType: "system", ActorID: uuid.Nil.String(), Action: "credentials.access", ResourceType: "rest", ResourceID: res,
			Metadata: []byte(`{"agent":"` + agent + `","outcome":"served"}`)},
		{ActorType: "system", ActorID: uuid.Nil.String(), Action: "llm.metering.ingest", ResourceType: "agent", ResourceID: uuid.NewString(),
			SquadID: squadB, Metadata: []byte(`{"model":"gpt-50%_off","task_id":"` + task + `"}`)},
		{ActorType: "user", ActorID: user, Action: "access.denied", ResourceType: "squad", ResourceID: squadB, SquadID: squadB},
	}
	// Two rows share a timestamp so the id tiebreak is exercised.
	stamps := []time.Duration{0, time.Minute, 2 * time.Minute, 3 * time.Minute, 3 * time.Minute}
	for i, e := range seed {
		e.Timestamp = base.Add(stamps[i])
		if err := store.RecordAudit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	actions := func(q AuditQuery) []string {
		t.Helper()
		rows, err := store.QueryAudit(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.Action)
		}
		return out
	}
	window := func(q AuditQuery) AuditQuery {
		q.Since, q.Until = base, base.Add(time.Hour)
		return q
	}

	all := actions(window(AuditQuery{}))
	if len(all) != 5 || all[2] != "credentials.access" || all[4] != "task.claim" {
		t.Fatalf("newest first = %v", all)
	}

	// Paging by cursor walks every row exactly once.
	var walked []string
	q := window(AuditQuery{Limit: 2})
	for {
		rows, err := store.QueryAudit(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			walked = append(walked, r.Action)
		}
		if len(rows) < 2 {
			break
		}
		last := rows[len(rows)-1]
		q.Before = &AuditCursor{Timestamp: last.Timestamp, ID: last.ID}
	}
	if !slices.Equal(walked, all) {
		t.Fatalf("cursor walk = %v, want %v", walked, all)
	}

	cases := []struct {
		name string
		q    AuditQuery
		want []string
	}{
		{"squad", AuditQuery{SquadID: squadA}, []string{"agent_permissions.set", "task.claim"}},
		{"agent by, about and on behalf", AuditQuery{AgentID: agent}, []string{"credentials.access", "agent_permissions.set", "task.claim"}},
		{"resource", AuditQuery{ResourceID: res}, []string{"credentials.access"}},
		{"task row or metadata", AuditQuery{TaskID: task}, []string{"llm.metering.ingest", "task.claim"}},
		{"text in action", AuditQuery{Text: "DENIED"}, []string{"access.denied"}},
		{"text with LIKE wildcards is literal", AuditQuery{Text: "50%_off"}, []string{"llm.metering.ingest"}},
		{"wildcard alone matches nothing extra", AuditQuery{Text: "%"}, []string{"llm.metering.ingest"}},
		{"text via resolved ids", AuditQuery{Text: "Ross", MatchIDs: []string{user}}, []string{"access.denied", "agent_permissions.set"}},
		{"until is exclusive", AuditQuery{Until: base.Add(time.Minute)}, []string{"task.claim"}},
		// S-431: the dashboard's recent errors.
		{"actions", AuditQuery{Actions: []string{"access.denied", "task.claim"}}, []string{"access.denied", "task.claim"}},
		{"squad list", AuditQuery{SquadIDs: []string{squadA, uuid.NewString()}}, []string{"agent_permissions.set", "task.claim"}},
		{"empty squad list matches nothing", AuditQuery{SquadIDs: []string{}}, []string{}},
		{"actions within squads", AuditQuery{SquadIDs: []string{squadA}, Actions: []string{"task.claim"}}, []string{"task.claim"}},
		// S-474: activity feeds leave bookkeeping out.
		{"exclude actions", AuditQuery{SquadID: squadA, ExcludeActions: []string{"task.claim"}}, []string{"agent_permissions.set"}},
		{"actions minus excluded", AuditQuery{Actions: []string{"access.denied", "task.claim"}, ExcludeActions: []string{"task.claim"}}, []string{"access.denied"}},
	}
	for _, c := range cases {
		got := actions(window(c.q))
		if c.name == "until is exclusive" {
			got = actions(AuditQuery{Since: base, Until: c.q.Until})
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
