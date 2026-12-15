package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-456: changes that used to write their audit entry after the fact now
// write it in the same transaction. For each store method below:
//   - with a good pending entry, the change and its entry both land;
//   - (Postgres) with an entry the audit insert rejects, the method fails
//     and the change does not land.

// s456Fixture is the state every case needs, built through the Store
// interface so both stores run the same cases.
type s456Fixture struct {
	tag      string
	user     *domain.User
	squad    *domain.Squad
	agent    *domain.Agent
	resource *domain.RegistryResource
}

func newS456Fixture(t *testing.T, store Store, user *domain.User, squad *domain.Squad, agent *domain.Agent) *s456Fixture {
	t.Helper()
	ctx := context.Background()
	tag := fmt.Sprintf("s456-%d", time.Now().UnixNano())
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResGit, Name: tag, Status: domain.ResourceActive,
		RegisteredBy: user.ID, OwnerUserID: user.ID, Manifest: []byte(`{}`),
	})
	require.NoError(t, err)
	return &s456Fixture{tag: tag, user: user, squad: squad, agent: agent, resource: res}
}

// entry builds a pending audit entry carrying the fixture tag, so the
// case can find it again. bad makes the Postgres insert fail: a NUL byte
// in a text column (SQLSTATE 22021) survives S-370 normalization.
func (f *s456Fixture) entry(action, resourceType, resourceID string, bad bool) context.Context {
	if bad {
		action += "\x00"
	}
	md, _ := json.Marshal(map[string]any{"test_tag": f.tag})
	return WithPendingAudit(context.Background(), NewAuditEntry("user", f.user.ID, action, resourceType, resourceID, f.squad.ID, md))
}

// s456Audits returns the metadata of the fixture's audit entries with
// this action.
func s456Audits(t *testing.T, store Store, f *s456Fixture, action string) []map[string]any {
	t.Helper()
	entries, err := store.ListAudit(context.Background(), f.squad.ID, 500)
	require.NoError(t, err)
	var out []map[string]any
	for _, e := range entries {
		if e.Action != action {
			continue
		}
		md := map[string]any{}
		require.NoError(t, json.Unmarshal(e.Metadata, &md))
		if md["test_tag"] == f.tag {
			out = append(out, md)
		}
	}
	return out
}

type s456Case struct {
	name   string
	action string
	// run makes the change with ctx and reports whether it is visible
	// afterwards; it is called with a bad entry first, then a good one.
	run func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error
	// landed reports whether the change is in the store.
	landed func(t *testing.T, store Store, f *s456Fixture) bool
	// check inspects the good entry's metadata (optional).
	check func(t *testing.T, f *s456Fixture, md map[string]any)
}

func s456Cases() []s456Case {
	ctxBg := context.Background()
	var grantID, standingID, confID, deadID, approveID, approvedGrantID string
	return []s456Case{
		{
			name: "CreateGrant", action: "access_grant.create",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				g, err := store.CreateGrant(ctx, &domain.AccessGrant{
					SquadID: f.squad.ID, GranteeType: domain.GranteeUser, GranteeID: f.user.ID,
					Permissions: "read", GrantedBy: f.user.ID,
				})
				if err == nil {
					grantID = g.ID
				}
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				grants, err := store.ListGrants(ctxBg, f.squad.ID)
				require.NoError(t, err)
				return len(grants) == 1
			},
		},
		{
			name: "RevokeGrant", action: "access_grant.delete",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				return store.RevokeGrant(ctx, grantID)
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				grants, err := store.ListGrants(ctxBg, f.squad.ID)
				require.NoError(t, err)
				return len(grants) == 0
			},
		},
		{
			name: "SetUserRole", action: "user.role_changed",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				return store.SetUserRole(ctx, f.user.ID, domain.RolePlatformAdmin)
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				u, err := store.GetUser(ctxBg, f.user.ID)
				require.NoError(t, err)
				return u.Role == domain.RolePlatformAdmin
			},
		},
		{
			name: "SetUserBudget", action: "budget.user.update",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				return store.SetUserBudget(ctx, f.user.ID, 42, f.user.ID)
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				_, err := store.GetUserBudget(ctxBg, f.user.ID)
				return err == nil
			},
		},
		{
			name: "UpdatePlatformBudgets", action: "budget.platform.update",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				v := 7.5
				// A clamp far above any budget changes no other test's rows.
				high := 999999.0
				_, err := store.UpdatePlatformBudgets(ctx, []PlatformBudgetWrite{{Key: f.tag, Value: &v}}, &high, f.user.ID)
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				settings, ok := store.(interface {
					GetPlatformSetting(context.Context, string) (string, bool, error)
				})
				require.True(t, ok)
				_, found, err := settings.GetPlatformSetting(ctxBg, f.tag)
				require.NoError(t, err)
				return found
			},
			check: func(t *testing.T, f *s456Fixture, md map[string]any) {
				require.EqualValues(t, 0, md["clamped_user_budgets"])
			},
		},
		{
			name: "UpdateConfirmationState", action: "confirmation.deny",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				if confID == "" {
					c, err := store.CreatePendingConfirmation(ctxBg, &domain.PendingConfirmation{
						ResourceID: f.resource.ID, AgentID: f.agent.ID, Tool: "t", ArgsHash: f.tag, RequestedBy: f.user.ID,
					})
					require.NoError(t, err)
					confID = c.ID
				}
				_, err := store.UpdateConfirmationState(ctx, confID, domain.ConfirmationPending, ConfirmationUpdate{
					State: domain.ConfirmationDenied, DeniedReason: "no",
				})
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				c, err := store.GetPendingConfirmation(ctxBg, confID)
				require.NoError(t, err)
				return c.State == domain.ConfirmationDenied
			},
		},
		{
			name: "UpsertStandingGrant", action: "standing_grant.create",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				g, err := store.UpsertStandingGrant(ctx, &domain.StandingGrant{
					ResourceID: f.resource.ID, AgentID: f.agent.ID, Tool: "t",
					ExpiresAt: time.Now().Add(time.Hour), CreatedBy: f.user.ID,
				})
				if err == nil {
					standingID = g.ID
				}
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				_, err := store.FindLiveStandingGrant(ctxBg, f.resource.ID, f.agent.ID, "t", time.Now())
				return err == nil
			},
			check: func(t *testing.T, f *s456Fixture, md map[string]any) {
				require.Equal(t, standingID, md["standing_grant_id"], "the store adds the upserted row's id")
			},
		},
		{
			name: "RevokeStandingGrant", action: "standing_grant.revoke",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				_, err := store.RevokeStandingGrant(ctx, standingID, time.Now())
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				_, err := store.FindLiveStandingGrant(ctxBg, f.resource.ID, f.agent.ID, "t", time.Now())
				return err != nil
			},
		},
		{
			name: "ApproveConfirmationStanding", action: "confirmation.approve_standing",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				if approveID == "" {
					c, err := store.CreatePendingConfirmation(ctxBg, &domain.PendingConfirmation{
						ResourceID: f.resource.ID, AgentID: f.agent.ID, Tool: "t2", ArgsHash: f.tag + "-a", RequestedBy: f.user.ID,
					})
					require.NoError(t, err)
					approveID = c.ID
				}
				_, g, err := store.ApproveConfirmationStanding(ctx, approveID, time.Now(), &domain.StandingGrant{
					ResourceID: f.resource.ID, AgentID: f.agent.ID, Tool: "t2",
					ExpiresAt: time.Now().Add(time.Hour), CreatedBy: f.user.ID,
				})
				if err == nil {
					approvedGrantID = g.ID
				}
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				c, err := store.GetPendingConfirmation(ctxBg, approveID)
				require.NoError(t, err)
				_, grantErr := store.FindLiveStandingGrant(ctxBg, f.resource.ID, f.agent.ID, "t2", time.Now())
				// Both changes land together or neither does.
				require.Equal(t, c.State == domain.ConfirmationApprovedStanding, grantErr == nil)
				return grantErr == nil
			},
			check: func(t *testing.T, f *s456Fixture, md map[string]any) {
				require.Equal(t, approvedGrantID, md["standing_grant_id"])
			},
		},
		{
			name: "ReplayDeadMessage", action: "dead_letter.replayed",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				if deadID == "" {
					msg, err := store.CreateMessage(ctxBg, &domain.Message{
						FromType: "user", FromID: f.user.ID, ToAgentID: f.agent.ID, SquadID: f.squad.ID,
						Type: domain.MessagePing, Payload: json.RawMessage(`{"body":"dead"}`), MaxAttempts: 1,
					})
					require.NoError(t, err)
					dead, err := store.FailMessage(ctxBg, f.agent.ID, msg.ID, "permanent failure")
					require.NoError(t, err)
					require.Equal(t, domain.MessageDead, dead.Status)
					deadID = dead.ID
				}
				_, err := store.ReplayDeadMessage(ctx, deadID)
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				msg, err := store.GetMessage(ctxBg, deadID)
				require.NoError(t, err)
				return msg.Status == domain.MessagePending
			},
		},
		{
			name: "ImportAgentMemory", action: "memory.import",
			run: func(t *testing.T, store Store, f *s456Fixture, ctx context.Context) error {
				_, err := store.ImportAgentMemory(ctx, []*domain.AgentMemory{
					importableMemory(f.agent.ID, "s456 memory", f.tag),
				})
				return err
			},
			landed: func(t *testing.T, store Store, f *s456Fixture) bool {
				mems, err := store.ListAgentMemory(ctxBg, f.agent.ID, f.squad.ID, nil, 50)
				require.NoError(t, err)
				return len(mems) == 1
			},
			check: func(t *testing.T, f *s456Fixture, md map[string]any) {
				require.EqualValues(t, 1, md["imported"])
				require.EqualValues(t, 0, md["skipped"])
			},
		},
	}
}

func runS456Cases(t *testing.T, store Store, f *s456Fixture, withFailures bool) {
	for _, c := range s456Cases() {
		t.Run(c.name, func(t *testing.T) {
			if withFailures {
				err := c.run(t, store, f, f.entry(c.action, "x", "", true))
				require.Error(t, err, "a failed audit write must fail the change")
				require.False(t, c.landed(t, store, f), "the change must not land without its audit entry")
				require.Empty(t, s456Audits(t, store, f, c.action))
			}
			require.NoError(t, c.run(t, store, f, f.entry(c.action, "x", "", false)))
			require.True(t, c.landed(t, store, f))
			mds := s456Audits(t, store, f, c.action)
			require.Len(t, mds, 1, "the change commits exactly one audit entry")
			if c.check != nil {
				c.check(t, f, mds[0])
			}
		})
	}
}

func TestMemoryAuditCommitsWithChange(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "s456@example.test", Name: "S456", Role: domain.RoleUser})
	require.NoError(t, err)
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "s456", OwnerID: user.ID})
	require.NoError(t, err)
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "s456-agent", Status: domain.AgentIdle})
	require.NoError(t, err)
	runS456Cases(t, store, newS456Fixture(t, store, user, squad, agent), false)
}

func TestPostgresAuditCommitsWithChange(t *testing.T) {
	store := postgresTestStore(t)
	pf := newPGFixture(t, store)
	f := newS456Fixture(t, store, pf.user, pf.squad, pf.agent)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = store.pool.Exec(ctx, `DELETE FROM platform_settings WHERE key = $1`, f.tag)
		_, _ = store.pool.Exec(ctx, `DELETE FROM standing_grants WHERE resource_id = $1`, f.resource.ID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM pending_confirmations WHERE resource_id = $1`, f.resource.ID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM user_budgets WHERE user_id = $1`, f.user.ID)
	})
	runS456Cases(t, store, f, true)
}

// A confirmation whose state already moved writes no audit entry.
func TestPostgresConfirmationConflictWritesNoAudit(t *testing.T) {
	store := postgresTestStore(t)
	pf := newPGFixture(t, store)
	f := newS456Fixture(t, store, pf.user, pf.squad, pf.agent)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM pending_confirmations WHERE resource_id = $1`, f.resource.ID)
	})
	c, err := store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: f.resource.ID, AgentID: f.agent.ID, Tool: "t", ArgsHash: f.tag, RequestedBy: f.user.ID,
	})
	require.NoError(t, err)
	_, err = store.UpdateConfirmationState(ctx, c.ID, domain.ConfirmationApprovedOnce, ConfirmationUpdate{State: domain.ConfirmationDenied})
	require.ErrorIs(t, err, ErrConflict)
	_, err = store.UpdateConfirmationState(f.entry("confirmation.deny", "x", "", false), "00000000-0000-0000-0000-000000000000",
		domain.ConfirmationPending, ConfirmationUpdate{State: domain.ConfirmationDenied})
	require.ErrorIs(t, err, ErrNotFound)
	require.Empty(t, s456Audits(t, store, f, "confirmation.deny"))
}
