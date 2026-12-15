package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/auth"
	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func TestSquadAgentTaskFlow(t *testing.T) {
	t.Parallel()

	handler := New(testConfig(), storage.NewMemoryStore())

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name":    "Core Squad",
		"mission": "ship the control plane",
	}, http.StatusCreated, &squad)
	require.NotEmpty(t, squad.ID)
	require.Equal(t, "Core Squad", squad.Name)
	require.NotEmpty(t, squad.Namespace)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name":                "Architect",
		"role":                "technical lead",
		"system_prompt":       "You are a pragmatic architecture lead.",
		"default_provider_id": legacyFieldValue,
		"default_model":       legacyFieldValue,
	}, http.StatusCreated, &agent)
	require.NotEmpty(t, agent.ID)
	require.Equal(t, squad.ID, agent.SquadID)
	// WP8 (0014): legacy default_provider_id/default_model are no longer
	// accepted; the decoder ignores them.
	require.Empty(t, agent.AIModelID)
	require.Equal(t, "You are a pragmatic architecture lead.", agent.SystemPrompt)
	// S-183: unset idle_timeout_sec now stores 0 = "follow the platform
	// idle scale-to-zero setting" (was: bake in the 300s deploy default).
	require.Equal(t, 0, agent.IdleTimeoutSec)

	var patchedAgent domain.Agent
	doJSON(t, handler, http.MethodPatch, pathAgentsPrefix+agent.ID, map[string]any{
		"system_prompt": "You review designs and call out risk.",
	}, http.StatusOK, &patchedAgent)
	require.Equal(t, "You review designs and call out risk.", patchedAgent.SystemPrompt)

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Design API slice",
		"description":       "first vertical slice",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)
	require.NotEmpty(t, task.ID)
	require.Equal(t, domain.TaskTodo, task.Status)
	require.Equal(t, agent.ID, task.AssigneeAgentID)

	var moved domain.Task
	doJSON(t, handler, http.MethodPost, pathTasksPrefix+task.ID+"/move", map[string]any{
		"status": statusInProgress,
	}, http.StatusOK, &moved)
	require.Equal(t, domain.TaskInProgress, moved.Status)

	var board struct {
		Board domain.Board  `json:"board"`
		Tasks []domain.Task `json:"tasks"`
	}
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathBoard, nil, http.StatusOK, &board)
	require.Equal(t, squad.ID, board.Board.SquadID)
	require.Len(t, board.Tasks, 1)
	require.Equal(t, moved.ID, board.Tasks[0].ID)
}

func TestValidationErrorEnvelope(t *testing.T) {
	t.Parallel()

	handler := New(testConfig(), storage.NewMemoryStore())

	var body map[string]map[string]string
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "",
	}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])
}

func TestTaskStatusValidationUsesErrorEnvelope(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Status Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Status Agent",
	}, http.StatusCreated, &agent)

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Validate status",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)

	var body map[string]map[string]string
	doJSON(t, handler, http.MethodPost, pathTasksPrefix+task.ID+"/move", map[string]any{
		"status": "not-real",
	}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])
	require.Equal(t, "status is invalid", body["error"]["message"])

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status": "todo",
	}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])
	require.Equal(t, "status must be in-review or done", body["error"]["message"])

	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyHeartbeat, map[string]any{
		"status": "paused",
	}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])
	require.Equal(t, "status is invalid", body["error"]["message"])
}

func TestOIDCAuthProvisionsUser(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), fakeOIDC{
		profile: &auth.Profile{
			Issuer:        testIssuer,
			Subject:       "subject-1",
			Email:         "User@Example.com",
			EmailVerified: true,
			Name:          "OIDC User",
		},
	})

	var user domain.User
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusOK, &user)
	require.Equal(t, "user@example.com", user.Email)
	require.Equal(t, testIssuer, user.OIDCIssuer)
	require.Equal(t, "subject-1", user.OIDCSubject)
	require.True(t, user.EmailVerified)
	require.Equal(t, "OIDC User", user.Name)
	require.Equal(t, domain.RoleUser, user.Role)
}

func TestOIDCAuthKeysUsersByIssuerAndSubject(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	profiles := headerOIDC{
		"Bearer first": {
			Issuer:        testIssuer,
			Subject:       "subject-a",
			Email:         "shared@example.com",
			EmailVerified: true,
			Name:          "First",
		},
		"Bearer second": {
			Issuer:        testIssuer,
			Subject:       "subject-b",
			Email:         "shared@example.com",
			EmailVerified: true,
			Name:          "Second",
		},
	}
	handler := NewWithOIDCAuthenticator(cfg, store, profiles)

	var first domain.User
	doJSONAuth(t, handler, "Bearer first", http.MethodGet, pathAuthMe, nil, http.StatusOK, &first)
	var second domain.User
	doJSONAuth(t, handler, "Bearer second", http.MethodGet, pathAuthMe, nil, http.StatusOK, &second)

	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, first.Email, second.Email)
	require.Equal(t, "subject-a", first.OIDCSubject)
	require.Equal(t, "subject-b", second.OIDCSubject)
}

func TestOIDCAuthRejectsInvalidBearer(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), fakeOIDC{
		err: auth.ErrUnauthorized,
	})

	var body map[string]map[string]string
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusUnauthorized, &body)
	require.Equal(t, "unauthorized", body["error"]["code"])
}

func TestAccessGrantAllowsReadButNotWrite(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	handler := NewWithOIDCAuthenticator(cfg, store, headerOIDC{
		authOwner:  {Email: "owner@example.com", Name: "Owner"},
		authViewer: {Email: "viewer@example.com", Name: "Viewer"},
	})

	var squad domain.Squad
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquads, map[string]any{
		"name": "Shared Squad",
	}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Shared Agent",
	}, http.StatusCreated, &agent)

	var viewer domain.User
	doJSONAuth(t, handler, authViewer, http.MethodGet, pathAuthMe, nil, http.StatusOK, &viewer)

	var denied map[string]map[string]string
	doJSONAuth(t, handler, authViewer, http.MethodGet, pathSquadsPrefix+squad.ID, nil, http.StatusForbidden, &denied)

	var grant domain.AccessGrant
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAccessGrants, map[string]any{
		"grantee_type": "user",
		"grantee_id":   viewer.ID,
		"permissions":  "talk",
	}, http.StatusCreated, &grant)
	require.Equal(t, viewer.ID, grant.GranteeID)

	doJSONAuth(t, handler, authViewer, http.MethodGet, pathSquadsPrefix+squad.ID, nil, http.StatusForbidden, &denied)

	var sent domain.Message
	doJSONAuth(t, handler, authViewer, http.MethodPost, pathAgentsPrefix+agent.ID+"/chat", map[string]any{
		"message": "talk grant allows chat",
	}, http.StatusCreated, &sent)
	require.Equal(t, viewer.ID, sent.FromID)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/access-grants/"+grant.ID, nil)
	req.Header.Set("Authorization", authOwner)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAccessGrants, map[string]any{
		"grantee_type": "user",
		"grantee_id":   viewer.ID,
		"permissions":  "read",
	}, http.StatusCreated, &grant)

	var readable domain.Squad
	doJSONAuth(t, handler, authViewer, http.MethodGet, pathSquadsPrefix+squad.ID, nil, http.StatusOK, &readable)
	require.Equal(t, squad.ID, readable.ID)

	var forbidden map[string]map[string]string
	var history []domain.Message
	doJSONAuth(t, handler, authViewer, http.MethodGet, pathAgentsPrefix+agent.ID+"/chat", nil, http.StatusOK, &history)
	require.Len(t, history, 1)

	doJSONAuth(t, handler, authViewer, http.MethodPost, pathAgentsPrefix+agent.ID+"/chat", map[string]any{
		"message": "read grant cannot chat",
	}, http.StatusForbidden, &forbidden)

	doJSONAuth(t, handler, authViewer, http.MethodPatch, pathSquadsPrefix+squad.ID, map[string]any{
		"mission": "take over",
	}, http.StatusForbidden, &forbidden)
	require.Equal(t, "forbidden", forbidden["error"]["code"])

	var audit []domain.AuditEntry
	doJSONAuth(t, handler, authOwner, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "access.denied")
}

// S-456: the grant's audit entry commits in the grant's own transaction, so
// creation no longer depends on the after-the-fact RecordAudit path (which
// this store fails). The store-level tests show a failed audit write rolls
// the grant back (TestPostgresAuditCommitsWithChange).
func TestAccessGrantCreateAuditsInItsTransaction(t *testing.T) {
	t.Parallel()

	base := storage.NewMemoryStore()
	store := failingAuditStore{MemoryStore: base}
	handler := New(testConfig(), store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Audit Required Squad",
	}, http.StatusCreated, &squad)
	viewer, err := base.UpsertUser(context.Background(), &domain.User{
		Email: "viewer@example.com",
		Name:  "Viewer",
		Role:  domain.RoleUser,
	})
	require.NoError(t, err)

	var created domain.AccessGrant
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAccessGrants, map[string]any{
		"grantee_type": "user",
		"grantee_id":   viewer.ID,
		"permissions":  "read",
	}, http.StatusCreated, &created)

	grants, err := base.ListGrants(context.Background(), squad.ID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	entries, err := base.ListAudit(context.Background(), squad.ID, 50)
	require.NoError(t, err)
	var actions []string
	for _, e := range entries {
		actions = append(actions, e.Action)
	}
	require.Contains(t, actions, "access_grant.create")
}

func TestRegistryRequiresPlatformAdminForWrites(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), headerOIDC{
		"Bearer user": {Email: "user@example.com", Name: "User"},
	})

	var body map[string]map[string]string
	doJSONAuth(t, handler, "Bearer user", http.MethodPost, pathProviders, map[string]any{
		"name":     "OpenAI",
		"kind":     "openai",
		"base_url": "https://api.openai.com/v1",
	}, http.StatusForbidden, &body)
	require.Equal(t, "forbidden", body["error"]["code"])
}

func TestRegistryAIProviderAndGenericResourceFlow(t *testing.T) {
	t.Parallel()

	handler := New(testConfig(), storage.NewMemoryStore())

	var provider domain.AIProvider
	doJSON(t, handler, http.MethodPost, pathProviders, map[string]any{
		"name":          "Local Llama",
		"kind":          openaiCompatible,
		"base_url":      localLLMBaseURL,
		"api_key_ref":   "secret/local-llama",
		"default_model": legacyFieldValue,
		"models":        []string{legacyFieldValue},
	}, http.StatusCreated, &provider)
	require.NotEmpty(t, provider.ID)
	require.Equal(t, domain.ResourceActive, provider.Status)
	// WP8 (0014): legacy default_model/models are no longer accepted on
	// providers; the decoder ignores them.
	require.Equal(t, localLLMBaseURL, provider.BaseURL)

	var providers []domain.AIProvider
	doJSON(t, handler, http.MethodGet, pathProviders, nil, http.StatusOK, &providers)
	require.Len(t, providers, 1)

	var updatedProvider domain.AIProvider
	doJSON(t, handler, http.MethodPatch, pathProvidersPrefix+provider.ID, map[string]any{
		"base_url": "http://localhost:8124/v1",
	}, http.StatusOK, &updatedProvider)
	require.Equal(t, "http://localhost:8124/v1", updatedProvider.BaseURL)

	var skill domain.RegistryResource
	doJSON(t, handler, http.MethodPost, pathSkills, map[string]any{
		"name":        "repo-reader",
		"description": "Read project files",
		"manifest": map[string]any{
			"version": "1",
		},
	}, http.StatusCreated, &skill)
	require.NotEmpty(t, skill.ID)
	require.Equal(t, domain.ResSkill, skill.Type)

	var updated domain.RegistryResource
	doJSON(t, handler, http.MethodPatch, pathSkillsPrefix+skill.ID, map[string]any{
		"description": "Read repository files",
	}, http.StatusOK, &updated)
	require.Equal(t, "Read repository files", updated.Description)

	req := httptest.NewRequest(http.MethodPost, pathSkillsPrefix+skill.ID+pathDeprecate, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	var deprecated domain.RegistryResource
	doJSON(t, handler, http.MethodGet, pathSkillsPrefix+skill.ID, nil, http.StatusOK, &deprecated)
	require.Equal(t, domain.ResourceDeprecated, deprecated.Status)
}

func TestAuditAndMeteringEndpoints(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Measured Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Metered Agent",
	}, http.StatusCreated, &agent)

	require.NoError(t, store.RecordMetering(context.Background(), &domain.MeteringEvent{
		AgentID:      agent.ID,
		SquadID:      squad.ID,
		ProviderID:   "",
		Model:        "local",
		InputTokens:  120,
		OutputTokens: 35,
		Cost:         0.42,
		Currency:     "USD",
	}))

	var squadUsage domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathMetering, nil, http.StatusOK, &squadUsage)
	require.Equal(t, 120, squadUsage.InputTokens)
	require.Equal(t, 35, squadUsage.OutputTokens)
	require.InDelta(t, 0.42, squadUsage.Cost, 0.0001)

	var agentUsage domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathMetering, nil, http.StatusOK, &agentUsage)
	require.Equal(t, 120, agentUsage.InputTokens)
	require.Equal(t, 35, agentUsage.OutputTokens)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.NotEmpty(t, audit)
	require.Contains(t, auditActions(audit), "agent.create")
	require.Contains(t, auditActions(audit), "squad.create")

	var summary domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, "/api/v1/metering/summary", nil, http.StatusOK, &summary)
	require.Equal(t, 155, summary.InputTokens+summary.OutputTokens)
}

func TestGatewayMeteringCallbackRecordsUsageAndAudit(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	cfg := testConfig()
	cfg.GatewayCallbackToken = callbackToken
	handler := New(cfg, store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Callback Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Callback Agent",
	}, http.StatusCreated, &agent)

	doGatewayCallback(t, handler, callbackToken, map[string]any{
		"agent_id":      agent.ID,
		"squad_id":      squad.ID,
		"model":         "openai/test-model",
		"input_tokens":  10,
		"output_tokens": 5,
		"cost":          0.12,
		"currency":      "USD",
	}, http.StatusAccepted)

	var usage domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathMetering, nil, http.StatusOK, &usage)
	require.Equal(t, 10, usage.InputTokens)
	require.Equal(t, 5, usage.OutputTokens)
	require.InDelta(t, 0.12, usage.Cost, 0.0001)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "llm.metering.ingest")
}

// S-238: the metering ingest must STAMP provider_id at write time from
// the resolved served model when the gateway omits it, and a
// reporter-supplied provider_id must always win.
func TestGatewayMeteringCallbackStampsProviderFromServedModel(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	cfg := testConfig()
	cfg.GatewayCallbackToken = callbackToken
	handler := New(cfg, store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Stamping Squad",
	}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Stamping Agent",
	}, http.StatusCreated, &agent)

	ctx := context.Background()
	provA, err := store.CreateAIProvider(ctx, &domain.AIProvider{Name: "stamp-prov-a", Kind: "openai", BaseURL: "https://a.test"})
	require.NoError(t, err)
	provB, err := store.CreateAIProvider(ctx, &domain.AIProvider{Name: "stamp-prov-b", Kind: "anthropic", BaseURL: "https://b.test"})
	require.NoError(t, err)
	_, err = store.CreateAIModel(ctx, &domain.AIModel{
		ProviderID: provA.ID, DisplayName: "A Served", ModelName: "stamp-served",
		Status: domain.ResourceActive, RegisteredBy: "tester",
	})
	require.NoError(t, err)

	// Reporter omits provider_id: ingest stamps the served model's provider.
	doGatewayCallback(t, handler, callbackToken, map[string]any{
		"agent_id": agent.ID, "squad_id": squad.ID,
		"model": "client-alias", "model_used": "stamp-served",
		"input_tokens": 4, "output_tokens": 2, "cost": 0.05, "currency": "USD",
	}, http.StatusAccepted)
	// Reporter supplies provider_id explicitly: it wins over the registry.
	doGatewayCallback(t, handler, callbackToken, map[string]any{
		"agent_id": agent.ID, "squad_id": squad.ID,
		"provider_id": provB.ID,
		"model":       "client-alias", "model_used": "stamp-served",
		"input_tokens": 3, "output_tokens": 1, "cost": 0.04, "currency": "USD",
	}, http.StatusAccepted)

	rows, err := store.SumMeteringDaily(ctx, time.Time{}, nil)
	require.NoError(t, err)
	require.Len(t, rows, 2, "one bucket per provider; stamping must not merge or split")

	byProv := map[string]domain.MeteringDailyRow{}
	for _, r := range rows {
		byProv[r.ProviderID] = r
	}
	require.Contains(t, byProv, provA.ID, "write-time stamp from served model")
	require.Contains(t, byProv, provB.ID, "reporter-supplied provider_id wins")
}

func TestGatewayMeteringCallbackRejectsBadToken(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.GatewayCallbackToken = callbackToken
	handler := New(cfg, storage.NewMemoryStore())

	doGatewayCallback(t, handler, "wrong-token", map[string]any{
		"agent_id": "agent-1",
		"squad_id": "squad-1",
	}, http.StatusUnauthorized)
}

func TestGatewayFailureCallbackRecordsAuditOnly(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	cfg := testConfig()
	cfg.GatewayCallbackToken = callbackToken
	handler := New(cfg, store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Failure Callback Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Failure Callback Agent",
	}, http.StatusCreated, &agent)

	doGatewayCallback(t, handler, callbackToken, map[string]any{
		"status":   "failure",
		"agent_id": agent.ID,
		"squad_id": squad.ID,
		"model":    "openai/test-model",
		"error":    "upstream timeout",
	}, http.StatusAccepted)

	var usage domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathMetering, nil, http.StatusOK, &usage)
	require.Equal(t, 0, usage.InputTokens+usage.OutputTokens)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "llm.failure")
}

// WP5 (ADR-0010 D8 + Risk 3): the metering ingest must store the served
// model, snapshot the bound AI Model's rates at event time, and compute
// cost FROM THE SNAPSHOT — never trusting the reporter's figure when a
// snapshot resolves, and never re-deriving from live pricing later.
func TestGatewayMeteringSnapshotsRatesAndComputesCost(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	cfg := testConfig()
	cfg.GatewayCallbackToken = callbackToken
	handler := New(cfg, store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Snapshot Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Snapshot Agent",
	}, http.StatusCreated, &agent)

	provider, err := store.CreateAIProvider(context.Background(), &domain.AIProvider{
		Name:         "snapshot-provider",
		Kind:         "openai",
		BaseURL:      "https://api.example.test",
		APIKeyRef:    "k8s:secret/snapshot-provider",
		RegisteredBy: squad.OwnerID,
	})
	require.NoError(t, err)
	primary, err := store.CreateAIModel(context.Background(), &domain.AIModel{
		ProviderID:   provider.ID,
		DisplayName:  "Primary Model",
		ModelName:    "primary-model",
		Pricing:      json.RawMessage(`{"input_per_1m":1,"cached_input_per_1m":0.1,"cache_write_per_1m":1.25,"output_per_1m":2}`),
		RegisteredBy: squad.OwnerID,
	})
	require.NoError(t, err)
	fallback, err := store.CreateAIModel(context.Background(), &domain.AIModel{
		ProviderID:   provider.ID,
		DisplayName:  "Fallback Model",
		ModelName:    "fallback-model",
		Pricing:      json.RawMessage(`{"input_per_1m":3,"cached_input_per_1m":0.3,"cache_write_per_1m":3.75,"output_per_1m":7}`),
		RegisteredBy: squad.OwnerID,
	})
	require.NoError(t, err)

	// Bind the agent directly on the store (the binding PATCH path is
	// covered by S-108 tests; here we only need the binding present at
	// metering time).
	storedAgent, err := store.GetAgent(context.Background(), agent.ID)
	require.NoError(t, err)
	storedAgent.AIModelID = primary.ID
	storedAgent.FallbackAIModelID = fallback.ID
	_, err = store.UpdateAgent(context.Background(), storedAgent)
	require.NoError(t, err)

	// A fallback-served turn: the reporter asks for primary but says the
	// fallback served it, and sends a bogus cost that must be ignored in
	// favour of the snapshot computation.
	doGatewayCallback(t, handler, callbackToken, map[string]any{
		"agent_id":      agent.ID,
		"squad_id":      squad.ID,
		"model":         "primary-model",
		"model_used":    "fallback-model",
		"input_tokens":  1000000,
		"output_tokens": 500000,
		"cost":          999.0,
		"currency":      "USD",
	}, http.StatusAccepted)

	// fallback pricing: 1M*3/1M + 0.5M*7/1M = 3 + 3.5 = 6.5
	var usage domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathMetering, nil, http.StatusOK, &usage)
	require.InDelta(t, 6.5, usage.Cost, 0.0001)

	// The snapshot must be frozen: changing live pricing afterwards must
	// not rewrite the historical cost.
	fallback.Pricing = json.RawMessage(`{"input_per_1m":100,"cached_input_per_1m":10,"cache_write_per_1m":125,"output_per_1m":200}`)
	_, err = store.UpdateAIModel(context.Background(), fallback)
	require.NoError(t, err)

	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathMetering, nil, http.StatusOK, &usage)
	require.InDelta(t, 6.5, usage.Cost, 0.0001)

	// The stored event's rate columns + served model are asserted at the
	// storage layer (metering_snapshot_test.go); the API-level checks
	// above prove the snapshot was computed at ingest and frozen.
}

// When no AI Model matches the served model, the ingest must keep the
// reporter-supplied cost and record NO snapshot rather than fabricating
// rates.
func TestGatewayMeteringWithoutResolvableModelKeepsReportedCost(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	cfg := testConfig()
	cfg.GatewayCallbackToken = callbackToken
	handler := New(cfg, store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Unpriced Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Unpriced Agent",
	}, http.StatusCreated, &agent)

	doGatewayCallback(t, handler, callbackToken, map[string]any{
		"agent_id":      agent.ID,
		"squad_id":      squad.ID,
		"model":         "unknown-model",
		"input_tokens":  10,
		"output_tokens": 5,
		"cost":          0.12,
		"currency":      "USD",
	}, http.StatusAccepted)

	var usage domain.MeteringEvent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathMetering, nil, http.StatusOK, &usage)
	require.InDelta(t, 0.12, usage.Cost, 0.0001)
}

func TestSquadAndAgentMutationsWriteCustomResources(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, &fakeCRWriter{})

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Runtime Squad",
	}, http.StatusCreated, &squad)

	var updatedSquad domain.Squad
	doJSON(t, handler, http.MethodPatch, pathSquadsPrefix+squad.ID, map[string]any{
		"mission": "run agents",
	}, http.StatusOK, &updatedSquad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Runner",
	}, http.StatusCreated, &agent)

	var updatedAgent domain.Agent
	doJSON(t, handler, http.MethodPatch, pathAgentsPrefix+agent.ID, map[string]any{
		"role": "worker",
	}, http.StatusOK, &updatedAgent)

	req := httptest.NewRequest(http.MethodDelete, pathAgentsPrefix+agent.ID, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	req = httptest.NewRequest(http.MethodDelete, pathSquadsPrefix+squad.ID, nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	events, err := store.ListKubernetesOutbox(context.Background(), "", 20)
	require.NoError(t, err)
	require.Equal(t, []string{
		domain.KubernetesOpUpsertSquad + ":" + squad.ID,
		domain.KubernetesOpUpsertSquad + ":" + squad.ID,
		domain.KubernetesOpUpsertAgent + ":" + agent.ID,
		domain.KubernetesOpUpsertAgent + ":" + agent.ID,
		domain.KubernetesOpDeleteAgent + ":" + agent.ID,
		domain.KubernetesOpDeleteSquad + ":" + squad.ID,
	}, outboxOperations(events))
}

func TestDeleteSquadDeletesAgentsAndCredentials(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Cleanup Squad",
	}, http.StatusCreated, &squad)

	var firstAgent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "First",
	}, http.StatusCreated, &firstAgent)
	var firstIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+firstAgent.ID+pathIdentity, nil, http.StatusCreated, &firstIdentity)

	var secondAgent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Second",
	}, http.StatusCreated, &secondAgent)
	var secondIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+secondAgent.ID+pathIdentity, nil, http.StatusCreated, &secondIdentity)

	req := httptest.NewRequest(http.MethodDelete, pathSquadsPrefix+squad.ID, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	_, err := store.GetAgent(context.Background(), firstAgent.ID)
	require.ErrorIs(t, err, storage.ErrNotFound)
	_, err = store.GetAgentIdentity(context.Background(), firstAgent.ID)
	require.ErrorIs(t, err, storage.ErrNotFound)

	events, err := store.ListKubernetesOutbox(context.Background(), "", 20)
	require.NoError(t, err)
	ops := outboxOperations(events)
	firstDelete := indexOf(ops, domain.KubernetesOpDeleteAgent+":"+firstAgent.ID)
	secondDelete := indexOf(ops, domain.KubernetesOpDeleteAgent+":"+secondAgent.ID)
	squadDelete := indexOf(ops, domain.KubernetesOpDeleteSquad+":"+squad.ID)
	require.NotEqual(t, -1, firstDelete)
	require.NotEqual(t, -1, secondDelete)
	require.NotEqual(t, -1, squadDelete)
	require.Less(t, firstDelete, squadDelete)
	require.Less(t, secondDelete, squadDelete)
	require.Contains(t, crWriter.deletedCredentialRefs, firstIdentity.CredentialRef)
	require.Contains(t, crWriter.deletedCredentialRefs, firstIdentity.VirtualKeyRef)
	require.Contains(t, crWriter.deletedCredentialRefs, secondIdentity.CredentialRef)
	require.Contains(t, crWriter.deletedCredentialRefs, secondIdentity.VirtualKeyRef)
}

func TestAgentIdentityCreateAndRotate(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Identity Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Identity Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	require.NotEmpty(t, identity.ID)
	require.Equal(t, agent.ID, identity.AgentID)
	require.Contains(t, identity.CredentialRef, "k8s://"+squad.Namespace+"/agent-"+agent.ID+"-credential-")
	require.Contains(t, identity.VirtualKeyRef, "k8s://"+squad.Namespace+"/agent-"+agent.ID+"-virtual-key-")
	require.NotEmpty(t, crWriter.credentialTokens[identity.CredentialRef])
	require.NotEmpty(t, crWriter.credentialTokens[identity.VirtualKeyRef])

	var conflict map[string]map[string]string
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusConflict, &conflict)
	require.Equal(t, "conflict", conflict["error"]["code"])

	var rotated domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+"/identity/rotate", nil, http.StatusOK, &rotated)
	require.Equal(t, identity.ID, rotated.ID)
	require.NotEqual(t, identity.CredentialRef, rotated.CredentialRef)
	require.False(t, rotated.RotatedAt.IsZero())
	require.NotEqual(t, identity.VirtualKeyRef, rotated.VirtualKeyRef)
	require.NotEmpty(t, crWriter.credentialTokens[rotated.CredentialRef])
	require.NotEmpty(t, crWriter.credentialTokens[rotated.VirtualKeyRef])

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "agent_identity.create")
	require.Contains(t, auditActions(audit), "agent_identity.rotate")
	require.Empty(t, crWriter.ops)
	require.Contains(t, crWriter.deletedCredentialRefs, identity.CredentialRef)
	require.Contains(t, crWriter.deletedCredentialRefs, identity.VirtualKeyRef)

	req := httptest.NewRequest(http.MethodDelete, pathAgentsPrefix+agent.ID, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.Contains(t, crWriter.deletedCredentialRefs, rotated.CredentialRef)
	require.Contains(t, crWriter.deletedCredentialRefs, rotated.VirtualKeyRef)
}

func TestAgentIdentityProvisionsLiteLLMVirtualKey(t *testing.T) {
	t.Parallel()

	var keyRequests []map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer sk-test-master", r.Header.Get("Authorization"))
		// S-GWREG: this test also registers an AI model, which now
		// provisions a gateway deployment. Serve the model surface
		// generically; the key assertions below are the point.
		if strings.HasPrefix(r.URL.Path, "/model/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"model_info": map[string]any{"id": "dep-test-1"}, "data": []any{}})
			return
		}
		require.Equal(t, "/key/generate", r.URL.Path)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		keyRequests = append(keyRequests, body)
		_ = json.NewEncoder(w).Encode(map[string]string{"key": "sk-agent-virtual-key", "token": "tok-agent-virtual-key"})
	}))
	defer gateway.Close()

	cfg := testConfig()
	cfg.LiteLLMAdminURL = gateway.URL
	cfg.LiteLLMMasterKey = "sk-test-master"
	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(cfg, store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Gateway Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Gateway Agent",
	}, http.StatusCreated, &agent)

	var provider domain.AIProvider
	doJSON(t, handler, http.MethodPost, pathProviders, map[string]any{
		"name":        "Local Llama",
		"kind":        "openai",
		"base_url":    "http://llama.local/v1",
		"api_key_ref": "secret/local-llama",
	}, http.StatusCreated, &provider)

	// WP3: the virtual key is compiled from the agent's model binding
	// (ADR-0010 D5), not from ai_provider grants. Register AI models,
	// grant them to the squad owner, and bind primary+fallback.
	modelDefault := createTestAIModel(t, handler, provider.ID, "openai/local-default")
	modelFast := createTestAIModel(t, handler, provider.ID, localFastModel)
	doJSON(t, handler, http.MethodPut, pathUsersPrefix+squad.OwnerID+pathModels,
		map[string]any{"model_ids": []string{modelDefault.ID, modelFast.ID}}, http.StatusOK, &[]domain.AIModel{})
	doJSON(t, handler, http.MethodPatch, pathAgentsPrefix+agent.ID, map[string]any{
		"ai_model_id":          modelDefault.ID,
		"fallback_ai_model_id": modelFast.ID,
	}, http.StatusOK, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	require.NotEmpty(t, identity.ID)
	require.Equal(t, "sk-agent-virtual-key", crWriter.credentialTokens[identity.VirtualKeyRef])
	require.Len(t, keyRequests, 1)
	// The invariant: primary AND fallback are both on the key so the
	// fallback is authorised during a primary outage.
	require.ElementsMatch(t, []any{"openai/local-default", localFastModel}, keyRequests[0]["models"])
	require.Contains(t, keyRequests[0], "router_settings", "D7 fallback policy must travel with the key")
	metadata := keyRequests[0]["metadata"].(map[string]any)
	require.Equal(t, agent.ID, metadata["skquad_agent_id"])
	require.Equal(t, squad.ID, metadata["skquad_squad_id"])
	require.Equal(t, localFastModel, metadata["skquad_fallback_model"])
}

func TestAgentPermissionsSetAndList(t *testing.T) {
	t.Parallel()

	handler := New(testConfig(), storage.NewMemoryStore())

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Permission Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Permissioned Agent",
	}, http.StatusCreated, &agent)

	var provider domain.AIProvider
	doJSON(t, handler, http.MethodPost, pathProviders, map[string]any{
		"name":     "Permission Provider",
		"kind":     openaiCompatible,
		"base_url": localLLMBaseURL,
	}, http.StatusCreated, &provider)

	var skill domain.RegistryResource
	doJSON(t, handler, http.MethodPost, pathSkills, map[string]any{
		"name": "permission-skill",
	}, http.StatusCreated, &skill)

	var skill2 domain.RegistryResource
	doJSON(t, handler, http.MethodPost, pathSkills, map[string]any{
		"name": "permission-skill-two",
	}, http.StatusCreated, &skill2)

	var perms []domain.AgentPermission
	doJSON(t, handler, http.MethodPut, pathAgentsPrefix+agent.ID+pathPermissions, []map[string]string{
		{"resource_type": string(domain.ResSkill), "resource_id": skill.ID},
		{"resource_type": string(domain.ResSkill), "resource_id": skill2.ID},
		{"resource_type": string(domain.ResSkill), "resource_id": skill.ID},
	}, http.StatusOK, &perms)
	require.Len(t, perms, 2)

	var listed []domain.AgentPermission
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathPermissions, nil, http.StatusOK, &listed)
	require.Equal(t, perms, listed)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "agent_permissions.set")

	var body map[string]map[string]string
	doJSON(t, handler, http.MethodPut, pathAgentsPrefix+agent.ID+pathPermissions, []map[string]string{
		{"resource_type": "not-real", "resource_id": provider.ID},
	}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])

	doJSON(t, handler, http.MethodPut, pathAgentsPrefix+agent.ID+pathPermissions, []map[string]string{
		{"resource_type": string(domain.ResTool), "resource_id": provider.ID},
	}, http.StatusNotFound, &body)
	require.Equal(t, "not_found", body["error"]["code"])
}

func TestAgentRuntimeResourcesReturnsGrantedActiveResources(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Runtime Resource Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Runtime Resource Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var provider domain.AIProvider
	doJSON(t, handler, http.MethodPost, pathProviders, map[string]any{
		"name":        "Gateway Model",
		"kind":        openaiCompatible,
		"base_url":    "http://llm-gateway/v1",
		"api_key_ref": "secret/provider-key",
	}, http.StatusCreated, &provider)

	var tool domain.RegistryResource
	doJSON(t, handler, http.MethodPost, "/api/v1/registry/tools", map[string]any{
		"name":        "echo",
		"description": "Echo messages",
		"endpoint":    "plugin://echo",
		"auth_ref":    "secret/tool-key",
		"manifest": map[string]any{
			"package_ref": "builtin://echo",
		},
	}, http.StatusCreated, &tool)

	var deprecated domain.RegistryResource
	doJSON(t, handler, http.MethodPost, pathSkills, map[string]any{
		"name": "old-skill",
	}, http.StatusCreated, &deprecated)
	doJSONNoBody(t, handler, http.MethodPost, pathSkillsPrefix+deprecated.ID+pathDeprecate, nil, http.StatusNoContent)

	var perms []domain.AgentPermission
	doJSON(t, handler, http.MethodPut, pathAgentsPrefix+agent.ID+pathPermissions, []map[string]string{
		{"resource_type": string(domain.ResTool), "resource_id": tool.ID},
		{"resource_type": string(domain.ResSkill), "resource_id": deprecated.ID},
	}, http.StatusOK, &perms)
	require.Len(t, perms, 2)

	// The ai_provider grant type is closed at the API (ADR-0010 / S-107);
	// seed the legacy grant directly — the runtime resource listing for
	// existing provider grants is still exercised until WP3 replaces it.
	require.NoError(t, store.GrantAgentPermission(context.Background(), &domain.AgentPermission{
		AgentID:      agent.ID,
		ResourceType: domain.ResAIProvider,
		ResourceID:   provider.ID,
		GrantedBy:    "test",
	}))

	var resources []map[string]any
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, "/api/v1/agents/me/resources", nil, http.StatusOK, &resources)

	require.Len(t, resources, 2)
	require.Equal(t, string(domain.ResAIProvider), resources[0]["resource_type"])
	require.Equal(t, provider.ID, resources[0]["resource_id"])
	require.Equal(t, "http://llm-gateway/v1", resources[0]["endpoint"])
	require.NotContains(t, resources[0], "api_key_ref")
	manifest := resources[0]["manifest"].(map[string]any)
	require.Equal(t, openaiCompatible, manifest["kind"])
	// WP8 (0014): the provider manifest no longer carries legacy
	// default_model/models.
	require.NotContains(t, manifest, "default_model")
	require.NotContains(t, manifest, "models")
	require.Equal(t, string(domain.ResTool), resources[1]["resource_type"])
	require.Equal(t, tool.ID, resources[1]["resource_id"])
	require.NotContains(t, resources[1], "auth_ref")
}

func TestAgentRuntimeTaskClaimAndStatusFlow(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Runtime Task Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Runtime Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, credential)

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Claim me",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)

	var listed []domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, pathMyTasks, nil, http.StatusOK, &listed)
	require.Len(t, listed, 1)
	require.Equal(t, task.ID, listed[0].ID)

	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)
	require.Equal(t, task.ID, claimed.ID)
	require.Equal(t, domain.TaskInProgress, claimed.Status)
	require.NotEmpty(t, claimed.ExecutionID)
	require.NotEmpty(t, claimed.FencingToken)

	doAgentJSONNoBody(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusNoContent)

	var currentAgent domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID, nil, http.StatusOK, &currentAgent)
	require.Equal(t, domain.AgentBusy, currentAgent.Status)

	var completed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status":        string(domain.TaskDone),
		"execution_id":  claimed.ExecutionID,
		"fencing_token": claimed.FencingToken,
	}, http.StatusOK, &completed)
	require.Equal(t, domain.TaskDone, completed.Status)

	doAgentJSONNoBody(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusNoContent)

	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID, nil, http.StatusOK, &currentAgent)
	require.Equal(t, domain.AgentIdle, currentAgent.Status)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "task.claim")
	require.Contains(t, auditActions(audit), "task.complete")
}

func TestBoardExposesActiveExecutionState(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Board Execution Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Board Execution Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, credential)

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Work in flight",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)

	readBoard := func() domain.Task {
		var board struct {
			Board domain.Board  `json:"board"`
			Tasks []domain.Task `json:"tasks"`
		}
		doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathBoard, nil, http.StatusOK, &board)
		require.Len(t, board.Tasks, 1)
		return board.Tasks[0]
	}

	before := readBoard()
	require.Empty(t, before.ExecutionID, "an unclaimed task must not look in flight")
	require.True(t, before.LeaseExpiresAt.IsZero())

	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)
	require.NotEmpty(t, claimed.ExecutionID)

	inFlight := readBoard()
	require.Equal(t, claimed.ExecutionID, inFlight.ExecutionID, "board must show the active execution")
	require.True(t, inFlight.LeaseExpiresAt.After(time.Now()), "board must carry the live lease deadline")
	require.Empty(t, inFlight.FencingToken, "fencing tokens must not leak to board readers")

	var completed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status":        string(domain.TaskDone),
		"execution_id":  claimed.ExecutionID,
		"fencing_token": claimed.FencingToken,
	}, http.StatusOK, &completed)
	require.Equal(t, domain.TaskDone, completed.Status)

	after := readBoard()
	require.Empty(t, after.ExecutionID, "a finished execution must stop showing as in flight")
}

func TestBoardAfterReaperShowsTaskRequeued(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Reaper Board Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Reaper Board Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, credential)

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Dead worker task",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)

	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)
	require.NotEmpty(t, claimed.ExecutionID)

	// The worker dies: reap with a cutoff past the 2-minute claim lease.
	reaped, err := store.ReapExpiredTaskExecutions(context.Background(), time.Now().Add(3*time.Minute))
	require.NoError(t, err)
	require.Len(t, reaped, 1)

	var board struct {
		Board domain.Board  `json:"board"`
		Tasks []domain.Task `json:"tasks"`
	}
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathBoard, nil, http.StatusOK, &board)
	require.Len(t, board.Tasks, 1)
	require.Equal(t, domain.TaskTodo, board.Tasks[0].Status, "reaped task must be back in the todo queue")
	require.Empty(t, board.Tasks[0].ExecutionID, "reaped task must not look in flight")
	require.True(t, board.Tasks[0].LeaseExpiresAt.IsZero())
}

func TestRunExecutionReaperReapsLapsedLeaseAndStops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := storage.NewMemoryStore()

	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "reaper-worker", OwnerID: "owner-1", Status: domain.SquadActive})
	require.NoError(t, err)
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "reaper-worker-agent", Status: domain.AgentIdle})
	require.NoError(t, err)
	board, err := store.GetBoard(ctx, squad.ID)
	require.NoError(t, err)
	task, err := store.CreateTask(ctx, &domain.Task{
		BoardID: board.ID, SquadID: squad.ID, Title: "lapsed lease",
		Status: domain.TaskTodo, AssigneeAgentID: agent.ID,
		CreatedByType: "user", CreatedByID: "owner-1",
	})
	require.NoError(t, err)

	// Claim with a 1ms lease so it lapses immediately.
	claimed, err := store.ClaimNextTask(ctx, agent.ID, "worker-1", time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, task.ID, claimed.ID)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		RunExecutionReaper(runCtx, store, 10*time.Millisecond, 0, true)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		got, err := store.GetTask(ctx, task.ID)
		require.NoError(t, err)
		if got.Status == domain.TaskTodo {
			break
		}
		require.True(t, time.Now().Before(deadline), "task was not re-queued by the reaper in time")
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reaper did not stop on context cancel")
	}
}

func TestAgentRuntimeRejectsStaleTaskExecutionFence(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Fenced Task Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Fenced Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Reject stale completion",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)

	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)

	var conflict map[string]map[string]string
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status":        "done",
		"execution_id":  claimed.ExecutionID,
		"fencing_token": "stale-token",
	}, http.StatusConflict, &conflict)
	require.Equal(t, "conflict", conflict["error"]["code"])

	var current domain.Task
	doJSON(t, handler, http.MethodGet, pathTasksPrefix+task.ID, nil, http.StatusOK, &current)
	require.Equal(t, domain.TaskInProgress, current.Status)

	var completed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status":        "done",
		"execution_id":  claimed.ExecutionID,
		"fencing_token": claimed.FencingToken,
	}, http.StatusOK, &completed)
	require.Equal(t, domain.TaskDone, completed.Status)
}

func TestAgentRuntimeTaskContextIncludesScopedMemory(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Context Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Context Agent",
	}, http.StatusCreated, &agent)
	var otherAgent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Other Agent",
	}, http.StatusCreated, &otherAgent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]
	var otherIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+otherAgent.ID+pathIdentity, nil, http.StatusCreated, &otherIdentity)
	otherCredential := crWriter.credentialTokens[otherIdentity.CredentialRef]

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Assemble context",
		"description":       "Use scoped memory",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)

	_, err := store.CreateAgentMemory(context.Background(), &domain.AgentMemory{
		AgentID:      agent.ID,
		SquadID:      squad.ID,
		Content:      "Same squad memory",
		SourceTaskID: task.ID,
		Metadata:     json.RawMessage(`{"kind":"task_completion"}`),
	})
	require.NoError(t, err)
	_, err = store.CreateAgentMemory(context.Background(), &domain.AgentMemory{
		AgentID:  agent.ID,
		Content:  "Private agent memory",
		Metadata: json.RawMessage(`{"kind":"note"}`),
	})
	require.NoError(t, err)
	_, err = store.CreateAgentMemory(context.Background(), &domain.AgentMemory{
		AgentID:  otherAgent.ID,
		SquadID:  squad.ID,
		Content:  "Wrong agent memory",
		Metadata: json.RawMessage(`{"kind":"note"}`),
	})
	require.NoError(t, err)

	var payload struct {
		Task   domain.Task          `json:"task"`
		Memory []domain.AgentMemory `json:"memory"`
		Limits map[string]int       `json:"limits"`
	}
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, pathMyTasksPrefix+task.ID+"/context?memory_limit=1", nil, http.StatusOK, &payload)

	require.Equal(t, task.ID, payload.Task.ID)
	require.Len(t, payload.Memory, 1)
	require.NotEqual(t, otherAgent.ID, payload.Memory[0].AgentID)
	require.Equal(t, 1, payload.Limits["memory_limit"])

	var forbidden map[string]map[string]string
	doAgentJSON(t, handler, otherAgent.ID, otherCredential, http.MethodGet, pathMyTasksPrefix+task.ID+"/context", nil, http.StatusForbidden, &forbidden)
	require.Equal(t, "forbidden", forbidden["error"]["code"])
}

func TestAgentRuntimeCompletionCanPersistMemory(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Completion Memory Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Completion Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Persist result",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)
	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)

	var completed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status":         "done",
		"summary":        durableSummary,
		"persist_memory": true,
		"execution_id":   claimed.ExecutionID,
		"fencing_token":  claimed.FencingToken,
	}, http.StatusOK, &completed)
	require.Equal(t, domain.TaskDone, completed.Status)

	memories, err := store.ListAgentMemory(context.Background(), agent.ID, squad.ID, nil, 10)
	require.NoError(t, err)
	require.Len(t, memories, 1)
	require.Equal(t, durableSummary, memories[0].Content)
	require.Equal(t, durableSummary, memories[0].RawContent)
	require.Equal(t, "raw_model_output", memories[0].TrustLevel)
	require.Equal(t, "task_completion", memories[0].Provenance)
	require.Equal(t, "pending_review", memories[0].ReviewStatus)
	require.Equal(t, task.ID, memories[0].SourceTaskID)
}

func TestAssignedTaskMirrorsAgentBusyAndCompletionMirrorsIdle(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Wake Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Wake Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Wake agent",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)
	currentAgent, err := store.GetAgent(context.Background(), agent.ID)
	require.NoError(t, err)
	require.Equal(t, domain.AgentBusy, currentAgent.Status)
	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)

	var completed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+task.ID+pathComplete, map[string]any{
		"status":        string(domain.TaskDone),
		"execution_id":  claimed.ExecutionID,
		"fencing_token": claimed.FencingToken,
	}, http.StatusOK, &completed)
	require.Equal(t, domain.TaskDone, completed.Status)
	currentAgent, err = store.GetAgent(context.Background(), agent.ID)
	require.NoError(t, err)
	require.Equal(t, domain.AgentIdle, currentAgent.Status)
}

func TestAgentCompletionStaysBusyWhenMoreAssignedWorkExists(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "More Work Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "More Work Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var first domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "First task",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &first)
	var second domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Second task",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &second)
	var claimed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksClaim, nil, http.StatusOK, &claimed)

	var completed domain.Task
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyTasksPrefix+first.ID+pathComplete, map[string]any{
		"status":        string(domain.TaskDone),
		"execution_id":  claimed.ExecutionID,
		"fencing_token": claimed.FencingToken,
	}, http.StatusOK, &completed)

	var currentAgent domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID, nil, http.StatusOK, &currentAgent)
	require.Equal(t, domain.AgentBusy, currentAgent.Status)
	require.NotEmpty(t, second.ID)
}

func TestAgentRuntimeAuthRejectsInvalidCredential(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Runtime Auth Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Runtime Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)

	var body map[string]map[string]string
	doAgentJSON(t, handler, agent.ID, "wrong", http.MethodGet, pathMyTasks, nil, http.StatusUnauthorized, &body)
	require.Equal(t, "unauthorized", body["error"]["code"])

	doAgentJSON(t, handler, agent.ID, identity.CredentialRef, http.MethodGet, pathMyTasks, nil, http.StatusUnauthorized, &body)
	require.Equal(t, "unauthorized", body["error"]["code"])

	var currentAgent domain.Agent
	doAgentJSON(t, handler, agent.ID, crWriter.credentialTokens[identity.CredentialRef], http.MethodPost, pathMyHeartbeat, map[string]string{
		"status": string(domain.AgentError),
	}, http.StatusOK, &currentAgent)
	require.Equal(t, domain.AgentError, currentAgent.Status)
}

func TestAgentMessagingInboxFlow(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Messaging Squad",
	}, http.StatusCreated, &squad)

	var sender domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Sender",
	}, http.StatusCreated, &sender)
	var recipient domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Recipient",
	}, http.StatusCreated, &recipient)

	var senderIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+sender.ID+pathIdentity, nil, http.StatusCreated, &senderIdentity)
	senderCredential := crWriter.credentialTokens[senderIdentity.CredentialRef]
	var recipientIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+recipient.ID+pathIdentity, nil, http.StatusCreated, &recipientIdentity)
	recipientCredential := crWriter.credentialTokens[recipientIdentity.CredentialRef]

	var sent domain.Message
	doAgentJSON(t, handler, sender.ID, senderCredential, http.MethodPost, pathMyMessages, map[string]any{
		"to_agent_id": recipient.ID,
		"type":        "consult",
		"message":     "please review",
	}, http.StatusCreated, &sent)
	require.Equal(t, "agent", sent.FromType)
	require.Equal(t, sender.ID, sent.FromID)
	require.Equal(t, recipient.ID, sent.ToAgentID)
	require.Equal(t, domain.MessageConsult, sent.Type)
	require.Equal(t, domain.MessagePending, sent.Status)
	require.JSONEq(t, `{"message":"please review"}`, string(sent.Payload))

	var recipientState domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+recipient.ID, nil, http.StatusOK, &recipientState)
	require.Equal(t, domain.AgentBusy, recipientState.Status)

	var inbox []domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodGet, pathMyMessages, nil, http.StatusOK, &inbox)
	require.Len(t, inbox, 1)
	require.Equal(t, sent.ID, inbox[0].ID)

	var acked domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodPost, pathMyMessagesPrefix+sent.ID+"/ack", nil, http.StatusOK, &acked)
	require.Equal(t, domain.MessageDelivered, acked.Status)
	require.False(t, acked.DeliveredAt.IsZero())

	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+recipient.ID, nil, http.StatusOK, &recipientState)
	require.Equal(t, domain.AgentIdle, recipientState.Status)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "message.send")
	require.Contains(t, auditActions(audit), "message.ack")
}

func TestAgentWorkWaitReportsAvailableWork(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Wait Squad",
	}, http.StatusCreated, &squad)

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Waiting Agent",
	}, http.StatusCreated, &agent)

	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var waitResponse agentWorkWaitResponse
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, "/api/v1/agents/me/work/wait?timeout_seconds=0", nil, http.StatusOK, &waitResponse)
	require.False(t, waitResponse.WorkAvailable)

	var task domain.Task
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title":             "Wake runtime",
		"assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)
	require.Equal(t, domain.TaskTodo, task.Status)

	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, "/api/v1/agents/me/work/wait?timeout_seconds=0", nil, http.StatusOK, &waitResponse)
	require.True(t, waitResponse.WorkAvailable)
}

func TestAgentMessageFailuresRetryThenDeadLetter(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Message Retry Squad",
	}, http.StatusCreated, &squad)
	var sender domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Sender",
	}, http.StatusCreated, &sender)
	var recipient domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Recipient",
	}, http.StatusCreated, &recipient)

	var senderIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+sender.ID+pathIdentity, nil, http.StatusCreated, &senderIdentity)
	senderCredential := crWriter.credentialTokens[senderIdentity.CredentialRef]
	var recipientIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+recipient.ID+pathIdentity, nil, http.StatusCreated, &recipientIdentity)
	recipientCredential := crWriter.credentialTokens[recipientIdentity.CredentialRef]

	var sent domain.Message
	doAgentJSON(t, handler, sender.ID, senderCredential, http.MethodPost, pathMyMessages, map[string]any{
		"to_agent_id":  recipient.ID,
		"type":         "consult",
		"message":      "unsupported for now",
		"max_attempts": 2,
	}, http.StatusCreated, &sent)
	require.Equal(t, 2, sent.MaxAttempts)

	var failed domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodPost, pathMyMessagesPrefix+sent.ID+"/fail", map[string]any{
		"reason": unsupportedHandoff,
	}, http.StatusOK, &failed)
	require.Equal(t, domain.MessagePending, failed.Status)
	require.Equal(t, 1, failed.Attempts)
	require.True(t, failed.NextRetryAt.After(time.Now().UTC()))

	var inbox []domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodGet, pathMyMessages, nil, http.StatusOK, &inbox)
	require.Empty(t, inbox)

	var recipientState domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+recipient.ID, nil, http.StatusOK, &recipientState)
	require.Equal(t, domain.AgentBusy, recipientState.Status)

	var dead domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodPost, pathMyMessagesPrefix+sent.ID+"/fail", map[string]any{
		"reason": unsupportedHandoff,
	}, http.StatusOK, &dead)
	require.Equal(t, domain.MessageDead, dead.Status)
	require.Equal(t, 2, dead.Attempts)
	require.Contains(t, dead.TerminalReason, unsupportedHandoff)

	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+recipient.ID, nil, http.StatusOK, &recipientState)
	require.Equal(t, domain.AgentIdle, recipientState.Status)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+squad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "message.fail")
}

func TestAgentMessageHistoryIncludesNonPendingMessages(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Message History Squad",
	}, http.StatusCreated, &squad)
	var sender domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Sender",
	}, http.StatusCreated, &sender)
	var recipient domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Recipient",
	}, http.StatusCreated, &recipient)

	var senderIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+sender.ID+pathIdentity, nil, http.StatusCreated, &senderIdentity)
	senderCredential := crWriter.credentialTokens[senderIdentity.CredentialRef]
	var recipientIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+recipient.ID+pathIdentity, nil, http.StatusCreated, &recipientIdentity)
	recipientCredential := crWriter.credentialTokens[recipientIdentity.CredentialRef]

	var sent domain.Message
	doAgentJSON(t, handler, sender.ID, senderCredential, http.MethodPost, pathMyMessages, map[string]any{
		"to_agent_id": recipient.ID,
		"type":        "consult",
		"message":     "hello recipient",
	}, http.StatusCreated, &sent)

	// Ack the message so it is no longer pending. The history endpoint must
	// still return it (it is the full chat history, not just the pending queue).
	var acked domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodPost, pathMyMessagesPrefix+sent.ID+"/ack", nil, http.StatusOK, &acked)
	require.Equal(t, domain.MessageDelivered, acked.Status)

	var pending []domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodGet, pathMyMessages, nil, http.StatusOK, &pending)
	require.Empty(t, pending)

	var history []domain.Message
	doAgentJSON(t, handler, recipient.ID, recipientCredential, http.MethodGet, "/api/v1/agents/me/messages/history", nil, http.StatusOK, &history)
	require.Len(t, history, 1)
	require.Equal(t, sent.ID, history[0].ID)
	require.Equal(t, domain.MessageDelivered, history[0].Status)
}

func TestExpiredAgentMessagesDoNotKeepAgentBusy(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Message Expiry Squad",
	}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Agent",
	}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]

	var sent domain.Message
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+"/chat", map[string]any{
		"message":     "short lived",
		"ttl_seconds": 1,
	}, http.StatusCreated, &sent)
	require.Equal(t, domain.MessagePending, sent.Status)

	time.Sleep(1100 * time.Millisecond)

	var inbox []domain.Message
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, pathMyMessages, nil, http.StatusOK, &inbox)
	require.Empty(t, inbox)

	var updated domain.Agent
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathMyHeartbeat, map[string]any{
		"status": "idle",
	}, http.StatusOK, &updated)
	require.Equal(t, domain.AgentIdle, updated.Status)

	var history []domain.Message
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+"/chat", nil, http.StatusOK, &history)
	require.Len(t, history, 1)
	require.Equal(t, domain.MessageExpired, history[0].Status)
	require.NotEmpty(t, history[0].TerminalReason)
}

func TestAgentCrossSquadMessageRequiresGrant(t *testing.T) {
	t.Parallel()

	crWriter := &fakeCRWriter{}
	handler := NewWithCRWriter(testConfig(), storage.NewMemoryStore(), crWriter)

	var sourceSquad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Source Squad",
	}, http.StatusCreated, &sourceSquad)
	var targetSquad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Target Squad",
	}, http.StatusCreated, &targetSquad)

	var sender domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+sourceSquad.ID+pathAgents, map[string]any{
		"name": "Sender",
	}, http.StatusCreated, &sender)
	var recipient domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+targetSquad.ID+pathAgents, map[string]any{
		"name": "Recipient",
	}, http.StatusCreated, &recipient)

	var senderIdentity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+sender.ID+pathIdentity, nil, http.StatusCreated, &senderIdentity)
	senderCredential := crWriter.credentialTokens[senderIdentity.CredentialRef]

	var denied map[string]map[string]string
	doAgentJSON(t, handler, sender.ID, senderCredential, http.MethodPost, pathMyMessages, map[string]any{
		"to_agent_id": recipient.ID,
		"type":        "ping",
	}, http.StatusForbidden, &denied)
	require.Equal(t, "forbidden", denied["error"]["code"])

	var grant domain.AccessGrant
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+targetSquad.ID+pathAccessGrants, map[string]any{
		"grantee_type": "agent",
		"grantee_id":   sender.ID,
		"permissions":  "talk",
	}, http.StatusCreated, &grant)

	var sent domain.Message
	doAgentJSON(t, handler, sender.ID, senderCredential, http.MethodPost, pathMyMessages, map[string]any{
		"to_agent_id": recipient.ID,
		"type":        "ping",
	}, http.StatusCreated, &sent)
	require.Equal(t, targetSquad.ID, sent.SquadID)
	require.Equal(t, domain.MessagePing, sent.Type)

	doAgentJSON(t, handler, sender.ID, senderCredential, http.MethodPost, pathMyMessages, map[string]any{
		"to_agent_id": recipient.ID,
		"type":        "delegate",
	}, http.StatusForbidden, &denied)

	var audit []domain.AuditEntry
	doJSON(t, handler, http.MethodGet, pathSquadsPrefix+targetSquad.ID+pathAudit, nil, http.StatusOK, &audit)
	require.Contains(t, auditActions(audit), "message.denied")
}

func TestUserChatCreatesAgentMessage(t *testing.T) {
	t.Parallel()

	handler := New(testConfig(), storage.NewMemoryStore())

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{
		"name": "Chat Squad",
	}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Chat Agent",
	}, http.StatusCreated, &agent)

	var sent domain.Message
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+"/chat", map[string]any{
		"message": "hello agent",
	}, http.StatusCreated, &sent)
	require.Equal(t, "user", sent.FromType)
	require.Equal(t, agent.ID, sent.ToAgentID)
	require.Equal(t, domain.MessagePending, sent.Status)

	var history []domain.Message
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+"/chat", nil, http.StatusOK, &history)
	require.Len(t, history, 1)
	require.Equal(t, sent.ID, history[0].ID)
}

func testConfig() *config.Config {
	return &config.Config{
		Addr:     ":0",
		AuthMode: config.AuthDev,
		DevEmail: "dev@skquad.local",
		DevName:  "Dev Admin",
		// S-361: httptest.NewRequest uses RemoteAddr 192.0.2.1, which dev
		// mode refuses without this. dev_auth_test.go covers the default.
		DevAuthAllowRemote:   true,
		DefaultIdleTimeout:   5 * time.Minute,
		ConsultTimeout:       15 * time.Minute,
		ConsultSweepInterval: 60 * time.Second,
		// TG-5: the CP→gateway shared token (MCP enumerate). S-359: the
		// CP's own internal listener must never accept it.
		GatewayInternalToken: testInternalToken,
		// S-359 (ADR-0021): the internal listener's audience and role
		// map. newTestServer injects a reviewer that knows the test
		// gateway's token (internal_test_harness_test.go).
		InternalAudience:      testAudience,
		InternalWorkloadRoles: testWorkloadRoles(),
	}
}

func doJSON(t *testing.T, handler http.Handler, method, path string, body any, wantStatus int, out any) {
	t.Helper()
	doJSONAuth(t, handler, "", method, path, body, wantStatus, out)
}

func doJSONNoBody(t *testing.T, handler http.Handler, method, path string, body any, wantStatus int) {
	t.Helper()

	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set(headerContentType, jsonContentType)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
}

func doGatewayCallback(t *testing.T, handler http.Handler, token string, body any, wantStatus int) {
	t.Helper()

	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gateway/metering", bytes.NewReader(payload))
	req.Header.Set(headerContentType, jsonContentType)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
}

func doJSONAuth(t *testing.T, handler http.Handler, authorization, method, path string, body any, wantStatus int, out any) {
	t.Helper()

	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}

	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set(headerContentType, jsonContentType)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	setTestGatewayToken(req)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), out))
}

func doAgentJSON(t *testing.T, handler http.Handler, agentID, token, method, path string, body any, wantStatus int, out any) {
	t.Helper()
	rec := doAgentRequest(t, handler, agentID, token, method, path, body)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), out))
}

func doAgentJSONNoBody(t *testing.T, handler http.Handler, agentID, token, method, path string, body any, wantStatus int) {
	t.Helper()
	rec := doAgentRequest(t, handler, agentID, token, method, path, body)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
}

func doAgentRequest(t *testing.T, handler http.Handler, agentID, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()

	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set(headerContentType, jsonContentType)
	}
	req.Header.Set("X-Skquad-Agent-ID", agentID)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

type fakeOIDC struct {
	profile *auth.Profile
	err     error
}

func (f fakeOIDC) Authenticate(context.Context, string) (*auth.Profile, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.profile == nil {
		return nil, errors.New("missing fake profile")
	}
	return f.profile, nil
}

type headerOIDC map[string]*auth.Profile

func (h headerOIDC) Authenticate(_ context.Context, authorization string) (*auth.Profile, error) {
	profile, ok := h[authorization]
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	return profile, nil
}

type failingAuditStore struct {
	*storage.MemoryStore
}

func (failingAuditStore) RecordAudit(context.Context, *domain.AuditEntry) error {
	return errors.New("audit unavailable")
}

func auditActions(entries []domain.AuditEntry) []string {
	actions := make([]string, 0, len(entries))
	for _, entry := range entries {
		actions = append(actions, entry.Action)
	}
	return actions
}

func outboxOperations(events []*domain.KubernetesOutboxEvent) []string {
	operations := make([]string, 0, len(events))
	for _, event := range events {
		operations = append(operations, event.Operation+":"+event.AggregateID)
	}
	return operations
}

func indexOf(values []string, needle string) int {
	for i, value := range values {
		if value == needle {
			return i
		}
	}
	return -1
}

type fakeCRWriter struct {
	ops                   []string
	agentStatuses         []domain.AgentStatus
	credentialTokens      map[string]string
	deletedCredentialRefs []string
}

func (f *fakeCRWriter) UpsertSquad(_ context.Context, squad *domain.Squad) error {
	f.ops = append(f.ops, "upsert-squad:"+squad.ID)
	return nil
}

func (f *fakeCRWriter) DeleteSquad(_ context.Context, squad *domain.Squad) error {
	f.ops = append(f.ops, "delete-squad:"+squad.ID)
	return nil
}

func (f *fakeCRWriter) UpsertAgent(_ context.Context, agent *domain.Agent, _ *domain.AgentIdentity) error {
	f.ops = append(f.ops, "upsert-agent:"+agent.ID)
	f.agentStatuses = append(f.agentStatuses, agent.Status)
	return nil
}

func (f *fakeCRWriter) DeleteAgent(_ context.Context, agent *domain.Agent) error {
	f.ops = append(f.ops, "delete-agent:"+agent.ID)
	return nil
}

func (f *fakeCRWriter) WriteAgentCredential(_ context.Context, credentialRef string, _ string, token string) error {
	if f.credentialTokens == nil {
		f.credentialTokens = map[string]string{}
	}
	f.credentialTokens[credentialRef] = token
	return nil
}

func (f *fakeCRWriter) DeleteAgentCredential(_ context.Context, credentialRef string) error {
	f.deletedCredentialRefs = append(f.deletedCredentialRefs, credentialRef)
	if f.credentialTokens != nil {
		delete(f.credentialTokens, credentialRef)
	}
	return nil
}

func TestOIDCGroupRoleBindingGrantsAdmin(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}

	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), fakeOIDC{
		profile: &auth.Profile{
			Issuer:        testIssuer,
			Subject:       "subject-rb-1",
			Email:         "rb@example.com",
			EmailVerified: true,
			Name:          "RB User",
			Groups:        []string{"example-org:limited", platformAdminGroup},
		},
	})

	var user domain.User
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusOK, &user)
	require.Equal(t, domain.RolePlatformAdmin, user.Role)
}

func TestOIDCGroupRoleBindingKeepsPlainUsersPlain(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}

	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), fakeOIDC{
		profile: &auth.Profile{
			Issuer:        testIssuer,
			Subject:       "subject-rb-2",
			Email:         "plain@example.com",
			EmailVerified: true,
			Name:          "Plain User",
			Groups:        []string{"example-org:limited"},
		},
	})

	var user domain.User
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusOK, &user)
	require.Equal(t, domain.RoleUser, user.Role)
}

// Bootstrap-only semantics: UpsertUser assigns role on INSERT, so a bound
// admin group grants platform_admin on the FIRST login. After the row
// exists, group claims never change it — the role is app-managed via
// PATCH /api/v1/users/{userID}/role, so in-app demotions stick across
// logins even if the principal is still in the bound IdP group.
func TestOIDCGroupRoleBindingBootstrapOnly(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{"skquad-admins"}
	store := storage.NewMemoryStore()

	profile := func(groups []string) *auth.Profile {
		return &auth.Profile{
			Issuer:        testIssuer,
			Subject:       "subject-rb-3",
			Email:         "changing@example.com",
			EmailVerified: true,
			Name:          "Changing User",
			Groups:        groups,
		}
	}

	// Plain first login.
	var first domain.User
	doJSON(t,
		NewWithOIDCAuthenticator(cfg, store, fakeOIDC{profile: profile([]string{"everyone"})}),
		http.MethodGet, pathAuthMe, nil, http.StatusOK, &first)
	require.Equal(t, domain.RoleUser, first.Role)

	// Gains the bound group => NO re-promotion of the existing row.
	// Role lifecycle is app-managed; group claims only bootstrap.
	var second domain.User
	doJSON(t,
		NewWithOIDCAuthenticator(cfg, store, fakeOIDC{profile: profile([]string{"skquad-admins"})}),
		http.MethodGet, pathAuthMe, nil, http.StatusOK, &second)
	require.Equal(t, first.ID, second.ID, "same principal must be reused, not duplicated")
	require.Equal(t, domain.RoleUser, second.Role, "existing rows are not promoted by group claims")

	// Loses the group => still plain (nothing was ever promoted).
	var third domain.User
	doJSON(t,
		NewWithOIDCAuthenticator(cfg, store, fakeOIDC{profile: profile([]string{"everyone"})}),
		http.MethodGet, pathAuthMe, nil, http.StatusOK, &third)
	require.Equal(t, domain.RoleUser, third.Role)
}

// With no admin groups configured, nobody is promoted via groups — and an
// operator-promoted admin is never silently stripped.
func TestOIDCNoAdminGroupsNeverPromotesOrStrips(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = nil
	store := storage.NewMemoryStore()

	profile := &auth.Profile{
		Issuer:        testIssuer,
		Subject:       "subject-rb-4",
		Email:         "nobody@example.com",
		EmailVerified: true,
		Name:          "Nobody",
		Groups:        []string{platformAdminGroup},
	}

	var first domain.User
	doJSON(t,
		NewWithOIDCAuthenticator(cfg, store, fakeOIDC{profile: profile}),
		http.MethodGet, pathAuthMe, nil, http.StatusOK, &first)
	require.Equal(t, domain.RoleUser, first.Role)

	require.NoError(t, store.SetUserRole(context.Background(), first.ID, domain.RolePlatformAdmin))

	var second domain.User
	doJSON(t,
		NewWithOIDCAuthenticator(cfg, store, fakeOIDC{profile: profile}),
		http.MethodGet, pathAuthMe, nil, http.StatusOK, &second)
	require.Equal(t, domain.RolePlatformAdmin, second.Role, "operator promotion must survive")
}

// --- S-103: registry deletes with in-use warnings ---

func TestDeleteRegistryResourceInUseWarnsThenForceDeletes(t *testing.T) {
	handler := New(testConfig(), storage.NewMemoryStore())

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "delete-squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "worker-one",
		"role": "worker",
	}, http.StatusCreated, &agent)
	var skill domain.RegistryResource
	doJSON(t, handler, http.MethodPost, pathSkills, map[string]any{
		"name":     "dangerous-skill",
		"manifest": map[string]any{"version": "1"},
	}, http.StatusCreated, &skill)

	doJSON(t, handler, http.MethodPut, pathAgentsPrefix+agent.ID+pathPermissions, []map[string]string{
		{"resource_type": "skill", "resource_id": skill.ID},
	}, http.StatusOK, &[]map[string]any{})

	// In-use delete must warn with 409 + usage list, not delete.
	var conflict struct {
		Error string        `json:"error"`
		Usage []deleteUsage `json:"usage"`
	}
	doJSON(t, handler, http.MethodDelete, pathSkillsPrefix+skill.ID, nil, http.StatusConflict, &conflict)
	require.Equal(t, "in_use", conflict.Error)
	require.Len(t, conflict.Usage, 1)
	require.Equal(t, agent.ID, conflict.Usage[0].AgentID)
	require.Equal(t, "worker-one", conflict.Usage[0].AgentName)
	require.Equal(t, squad.ID, conflict.Usage[0].SquadID)

	// Resource still exists after the refused delete.
	doJSON(t, handler, http.MethodGet, pathSkillsPrefix+skill.ID, nil, http.StatusOK, &skill)

	// Force delete succeeds and revokes the dangling grant.
	doJSONNoBody(t, handler, http.MethodDelete, pathSkillsPrefix+skill.ID+forceQuery, nil, http.StatusNoContent)
	doJSON(t, handler, http.MethodGet, pathSkillsPrefix+skill.ID, nil, http.StatusNotFound, &map[string]any{})

	var perms []domain.AgentPermission
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID+pathPermissions, nil, http.StatusOK, &perms)
	for _, p := range perms {
		require.NotEqual(t, skill.ID, p.ResourceID, "force delete must revoke grants to the deleted resource")
	}
}

func TestDeleteAIProviderInUseWarnsThenForceDeletes(t *testing.T) {
	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "prov-squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "llm-worker",
		"role": "worker",
	}, http.StatusCreated, &agent)
	var provider domain.AIProvider
	doJSON(t, handler, http.MethodPost, pathProviders, map[string]any{
		"name":     "delete-me-llm",
		"kind":     "openai",
		"base_url": "http://example.invalid",
	}, http.StatusCreated, &provider)

	// The ai_provider grant type is closed at the API (ADR-0010 / S-107);
	// seed the legacy grant directly to exercise the S-103 delete warning.
	require.NoError(t, store.GrantAgentPermission(context.Background(), &domain.AgentPermission{
		AgentID:      agent.ID,
		ResourceType: domain.ResAIProvider,
		ResourceID:   provider.ID,
		GrantedBy:    "test",
	}))

	var conflict struct {
		Error string        `json:"error"`
		Usage []deleteUsage `json:"usage"`
	}
	doJSON(t, handler, http.MethodDelete, pathProvidersPrefix+provider.ID, nil, http.StatusConflict, &conflict)
	require.Equal(t, "in_use", conflict.Error)
	require.Len(t, conflict.Usage, 1)
	require.Equal(t, agent.ID, conflict.Usage[0].AgentID)

	// Unused resources delete without force.
	var spare domain.RegistryResource
	doJSON(t, handler, http.MethodPost, pathSkills, map[string]any{
		"name":     "spare-skill",
		"manifest": map[string]any{"version": "1"},
	}, http.StatusCreated, &spare)
	doJSONNoBody(t, handler, http.MethodDelete, pathSkillsPrefix+spare.ID, nil, http.StatusNoContent)

	doJSONNoBody(t, handler, http.MethodDelete, pathProvidersPrefix+provider.ID+forceQuery, nil, http.StatusNoContent)
	doJSON(t, handler, http.MethodGet, pathProvidersPrefix+provider.ID, nil, http.StatusNotFound, &map[string]any{})
}

func TestDeleteRegistryResourceNotFound(t *testing.T) {
	handler := New(testConfig(), storage.NewMemoryStore())
	doJSONNoBody(t, handler, http.MethodDelete, "/api/v1/registry/skills/11111111-1111-1111-1111-111111111111", nil, http.StatusNotFound)
	doJSONNoBody(t, handler, http.MethodDelete, "/api/v1/registry/ai-providers/11111111-1111-1111-1111-111111111111", nil, http.StatusNotFound)
}
