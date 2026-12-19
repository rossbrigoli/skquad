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

func TestSquadWorkloadNamespaceFollowsOperator(t *testing.T) {
	t.Parallel()
	// The operator's SquadNamespace: spec.namespace, else squad-<id>.
	require.Equal(t, "team-a", squadWorkloadNamespace(&domain.Squad{ID: "s1", Namespace: "team-a"}))
	require.Equal(t, "squad-s1", squadWorkloadNamespace(&domain.Squad{ID: "s1"}))
	require.Equal(t, "squad-s1", squadWorkloadNamespace(&domain.Squad{ID: "s1", Namespace: "  "}))
}
