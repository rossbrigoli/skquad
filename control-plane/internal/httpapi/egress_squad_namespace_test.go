// ADR-0030: squad_namespace in the agent policy snapshot.
package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/skquad-ai/skquad/control-plane/internal/domain"
)

func TestPolicySnapshotSquadNamespace(t *testing.T) {
	f := newS386Fixture(t)
	agent, err := f.store.GetAgent(ctxBackground(), f.agentID)
	require.NoError(t, err)
	squad, err := f.store.GetSquad(ctxBackground(), agent.SquadID)
	require.NoError(t, err)
	require.NotEmpty(t, squad.Namespace)

	snap, body, _ := f.policy(t)
	require.Equal(t, squad.Namespace, snap.SquadNamespace)
	require.Contains(t, body, `"squad_namespace":"`+squad.Namespace+`"`)
}

// The same cases are pinned against the operator's SquadNamespace in
// operator/internal/controller (TestSquadNamespaceMatchesControlPlane):
// a drift would send the gateway to the wrong namespace in squad mode.
func TestSquadWorkloadNamespaceFollowsOperator(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ id, namespace, want string }{
		{"s1", "team-a", "team-a"},
		{"s1", "", "squad-s1"},
		{"22222222-2222-2222-2222-222222222222", "", "squad-22222222-2222-2222-2222-222222222222"},
	} {
		require.Equal(t, c.want, squadWorkloadNamespace(&domain.Squad{ID: c.id, Namespace: c.namespace}))
	}
}
