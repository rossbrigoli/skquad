package storage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-370: audit entries that Postgres would reject (non-uuid ids, unknown
// actor type, non-object metadata) are rewritten into a storable shape
// instead of being lost.

func mdOf(t *testing.T, e *domain.AuditEntry) map[string]any {
	t.Helper()
	md := map[string]any{}
	require.NoError(t, json.Unmarshal(e.Metadata, &md))
	return md
}

func TestNormalizeAuditEntryLeavesValidEntriesAlone(t *testing.T) {
	in := &domain.AuditEntry{
		ActorType: "user", ActorID: uuid.NewString(), Action: "x",
		ResourceType: "squad", ResourceID: uuid.NewString(), SquadID: uuid.NewString(),
		Metadata: json.RawMessage(`{"k":"v"}`),
	}
	require.Same(t, in, normalizeAuditEntry(in), "a storable entry is returned as-is")
	for _, md := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`  `)} {
		e := *in
		e.Metadata = md
		require.Same(t, &e, normalizeAuditEntry(&e), "empty metadata is fine (stores default to {})")
	}
	require.Nil(t, normalizeAuditEntry(nil))
}

func TestNormalizeAuditEntryMapsNonUUIDs(t *testing.T) {
	in := &domain.AuditEntry{
		ActorType: "system", ActorID: "budget-enforcement", Action: "budget.chat_expired",
		ResourceType: "builtin_tools", ResourceID: "web_fetch", SquadID: "not-a-squad",
		Metadata: json.RawMessage(`{"reason":"expired","actor_label":"caller-set"}`),
	}
	orig := *in
	out := normalizeAuditEntry(in)
	require.Equal(t, orig, *in, "the caller's entry is never modified")
	require.Equal(t, uuid.Nil.String(), out.ActorID)
	require.Equal(t, "system", out.ActorType)
	require.Empty(t, out.ResourceID)
	require.Empty(t, out.SquadID)
	md := mdOf(t, out)
	require.Equal(t, "expired", md["reason"], "existing metadata is kept")
	require.Equal(t, "caller-set", md["actor_label"], "an existing key is never overwritten")
	require.Equal(t, "web_fetch", md["resource_ref"])
	require.Equal(t, "not-a-squad", md["squad_ref"])
}

func TestNormalizeAuditEntryActorEdgeCases(t *testing.T) {
	cases := []struct {
		name, actorType, actorID string
		wantType, wantLabel      string
		wantTypeLabel            string
	}{
		{"empty actor id", "system", "", "system", "", ""},
		{"label actor", "system", "tool-gateway", "system", "tool-gateway", ""},
		{"urn uuid form", "user", "urn:uuid:" + uuid.Nil.String()[:36], "user", "urn:uuid:" + uuid.Nil.String()[:36], ""},
		{"braced uuid", "agent", "{" + uuid.NewString() + "}", "agent", "*", ""},
		{"unknown actor type", "service", uuid.Nil.String(), "system", "", "service"},
		{"empty actor type", "", "x", "system", "x", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := normalizeAuditEntry(&domain.AuditEntry{ActorType: tc.actorType, ActorID: tc.actorID, Action: "a"})
			require.Equal(t, tc.wantType, out.ActorType)
			require.True(t, isCanonicalUUID(out.ActorID))
			md := mdOf(t, out)
			switch tc.wantLabel {
			case "":
				_, has := md["actor_label"]
				if tc.actorID == uuid.Nil.String() {
					require.False(t, has)
				}
			case "*":
				require.NotEmpty(t, md["actor_label"])
			default:
				require.Equal(t, tc.wantLabel, md["actor_label"])
			}
			if tc.wantTypeLabel != "" {
				require.Equal(t, tc.wantTypeLabel, md["actor_type_label"])
			}
		})
	}
}

func TestNormalizeAuditEntryWrapsBadMetadata(t *testing.T) {
	for _, raw := range []string{`not json`, `[1,2]`, `"s"`, `42`, `null`} {
		t.Run(raw, func(t *testing.T) {
			out := normalizeAuditEntry(&domain.AuditEntry{
				ActorType: "user", ActorID: uuid.NewString(), Action: "a", Metadata: json.RawMessage(raw),
			})
			md := mdOf(t, out)
			require.Equal(t, raw, md["original_metadata"])
		})
	}
}

func TestNormalizeAuditEntryCapsLabels(t *testing.T) {
	long := make([]byte, 1000)
	for i := range long {
		long[i] = 'a'
	}
	out := normalizeAuditEntry(&domain.AuditEntry{ActorType: "system", ActorID: string(long), Action: "a"})
	require.Len(t, mdOf(t, out)["actor_label"], auditLabelCap)
}

func TestMemoryStoreRecordAuditNormalizes(t *testing.T) {
	// The memory store now refuses the same shapes Postgres does, so unit
	// tests can no longer hide a call site that Postgres would drop.
	store := NewMemoryStore()
	ctx := context.Background()
	require.NoError(t, store.RecordAudit(ctx, &domain.AuditEntry{
		ActorType: "system", ActorID: "budget-enforcement", Action: "budget.chat_expired",
		ResourceType: "squad", ResourceID: "squad-name",
	}))
	entries, err := store.ListAudit(ctx, "", 10)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, uuid.Nil.String(), entries[0].ActorID)
	require.Empty(t, entries[0].ResourceID)
	md := mdOf(t, entries[0])
	require.Equal(t, "budget-enforcement", md["actor_label"])
	require.Equal(t, "squad-name", md["resource_ref"])
}

func TestPostgresRecordAuditStoresNonUUIDActors(t *testing.T) {
	// S-370 regression: before the guard these inserts failed (uuid cast,
	// actor_type CHECK, jsonb parse) and the row was silently lost.
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)

	bad := []*domain.AuditEntry{
		{ActorType: "system", ActorID: "budget-enforcement", Action: "s370.budget", ResourceType: "squad", ResourceID: f.squad.ID, SquadID: f.squad.ID},
		{ActorType: "system", ActorID: "tool-gateway", Action: "s370.creds", ResourceType: "rest", ResourceID: "not-a-uuid", SquadID: f.squad.ID},
		{ActorType: "system", ActorID: "", Action: "s370.empty", SquadID: f.squad.ID},
		{ActorType: "service", ActorID: uuid.NewString(), Action: "s370.type", SquadID: f.squad.ID},
		{ActorType: "user", ActorID: f.user.ID, Action: "s370.md", SquadID: f.squad.ID, Metadata: json.RawMessage(`not json`)},
	}
	for _, e := range bad {
		require.NoError(t, store.RecordAudit(ctx, e), e.Action)
	}

	entries, err := store.ListAudit(ctx, f.squad.ID, 100)
	require.NoError(t, err)
	byAction := map[string]*domain.AuditEntry{}
	for _, e := range entries {
		byAction[e.Action] = e
	}
	for _, e := range bad {
		require.Contains(t, byAction, e.Action, "row must be stored, not dropped")
	}
	require.Equal(t, uuid.Nil.String(), byAction["s370.budget"].ActorID)
	require.Equal(t, "budget-enforcement", mdOf(t, byAction["s370.budget"])["actor_label"])
	require.Empty(t, byAction["s370.creds"].ResourceID)
	require.Equal(t, "not-a-uuid", mdOf(t, byAction["s370.creds"])["resource_ref"])
	require.Equal(t, "system", byAction["s370.type"].ActorType)
	require.Equal(t, "service", mdOf(t, byAction["s370.type"])["actor_type_label"])
	require.Equal(t, "not json", mdOf(t, byAction["s370.md"])["original_metadata"])
}

func TestPostgresPendingAuditWithNonUUIDResourceDoesNotRollBack(t *testing.T) {
	// A pending (transactional) audit with a non-uuid resource id used to
	// fail the INSERT and roll back the whole mutation.
	store := postgresTestStore(t)
	ctx := WithPendingAudit(context.Background(),
		NewAuditEntry("system", "some-service", "s370.builtin", "builtin_tools", "exec", "", []byte(`{"tool":"exec"}`)))
	enabled := true
	_, err := store.UpdateBuiltinTool(ctx, "exec", &enabled, nil, "")
	require.NoError(t, err, "the mutation must commit")

	entries, err := store.ListAudit(context.Background(), "", 500)
	require.NoError(t, err)
	var got *domain.AuditEntry
	for _, e := range entries {
		if e.Action == "s370.builtin" {
			got = e
		}
	}
	require.NotNil(t, got, "the audit row must be stored with the mutation")
	md := mdOf(t, got)
	require.Equal(t, "some-service", md["actor_label"])
	require.Equal(t, "exec", md["resource_ref"])
}
