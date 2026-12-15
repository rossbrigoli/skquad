package httpapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/promptcompo"
)

func TestReportingPromptConsultAndReply(t *testing.T) {
	s, store, engineer := factTestSetup(t)
	ctx := context.Background()
	manager, err := store.CreateAgent(ctx, &domain.Agent{
		SquadID: engineer.SquadID, Name: "Project Manager", AIModelID: "model", IdentityID: "identity",
	})
	require.NoError(t, err)
	engineer.SystemPrompt = "Review API changes."
	before, err := s.composePromptForAgent(ctx, engineer)
	require.NoError(t, err)
	require.NotContains(t, before.Prompt, "target_agent=")

	engineer.ReportsToAgentID = manager.ID
	engineer, err = store.UpdateAgent(ctx, engineer)
	require.NoError(t, err)
	after, err := s.composePromptForAgent(ctx, engineer)
	require.NoError(t, err)
	require.NotEqual(t, before.SHA256, after.SHA256)
	require.Contains(t, after.Prompt, `type=consult and target_agent="Project Manager"`)
	require.Contains(t, after.Prompt, "Keep the assignment")
	require.Equal(t, promptcompo.TierSquad, after.Tiers[1].Name)
	require.Equal(t, "Review API changes.", after.Tiers[2].Content)

	lead, err := s.composePromptForAgent(ctx, manager)
	require.NoError(t, err)
	require.Contains(t, lead.Prompt, "The platform returns consult answers to the sender")
	require.NotContains(t, lead.Prompt, "target_agent=")

	engineer.ReportsToAgentID = ""
	engineer, err = store.UpdateAgent(ctx, engineer)
	require.NoError(t, err)
	removed, err := s.composePromptForAgent(ctx, engineer)
	require.NoError(t, err)
	require.Equal(t, before.SHA256, removed.SHA256)
}

func TestReportingPromptRequiresAvailableManagerAndMessaging(t *testing.T) {
	s, store, engineer := factTestSetup(t)
	ctx := context.Background()
	manager, err := store.CreateAgent(ctx, &domain.Agent{SquadID: engineer.SquadID, Name: "Lead"})
	require.NoError(t, err)
	engineer.ReportsToAgentID = manager.ID
	assertUnavailable := func() {
		t.Helper()
		comp, err := s.composePromptForAgent(ctx, engineer)
		require.NoError(t, err)
		require.Contains(t, comp.Prompt, "cannot currently be consulted")
		require.NotContains(t, comp.Prompt, "target_agent=")
	}
	assertUnavailable()
	manager.AIModelID = "model"
	_, err = store.UpdateAgent(ctx, manager)
	require.NoError(t, err)
	assertUnavailable()
	manager.IdentityID = "identity"
	_, err = store.UpdateAgent(ctx, manager)
	require.NoError(t, err)
	enabled := false
	_, err = store.UpdateBuiltinTool(ctx, domain.BuiltinToolSendMessage, &enabled, nil, "admin")
	require.NoError(t, err)
	assertUnavailable()
	enabled = true
	_, err = store.UpdateBuiltinTool(ctx, domain.BuiltinToolSendMessage, &enabled, nil, "admin")
	require.NoError(t, err)
	grants, err := store.ListAgentBuiltinGrants(ctx, engineer.ID)
	require.NoError(t, err)
	etag := domain.BuiltinGrantsETag(domain.CanonicalBuiltinGrants(grants))
	require.NoError(t, store.SetAgentBuiltinGrants(ctx, engineer.ID, nil, etag, "admin"))
	assertUnavailable()
}

func TestReportingPromptUsesLiteralNamesFromCurrentSquadOnly(t *testing.T) {
	s, store, engineer := factTestSetup(t)
	ctx := context.Background()
	manager, err := store.CreateAgent(ctx, &domain.Agent{
		SquadID: engineer.SquadID, Name: "Lead \"A\"\n{{agent.name}}", AIModelID: "model", IdentityID: "identity",
	})
	require.NoError(t, err)
	engineer.ReportsToAgentID = manager.ID
	comp, err := s.composePromptForAgent(ctx, engineer)
	require.NoError(t, err)
	require.Contains(t, comp.Prompt, `target_agent="Lead \"A\"\n\u007b\u007bagent.name}}"`)
	require.NotContains(t, comp.Prompt, "\n"+engineer.Name+"\"")
	manager.SquadID = "different-squad"
	tools, err := store.ListBuiltinTools(ctx)
	require.NoError(t, err)
	instructions, err := s.reportingInstructions(ctx, engineer, []*domain.Agent{manager}, tools)
	require.NoError(t, err)
	require.NotContains(t, instructions, "target_agent=")
	require.NotContains(t, rosterField("</skquad_platform>"), "<")
}
