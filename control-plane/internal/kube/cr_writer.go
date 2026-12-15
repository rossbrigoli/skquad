// Package kube mirrors control-plane domain state into Kubernetes custom
// resources consumed by the skquad operator.
package kube

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	bearerPrefix     = "Bearer "
	controlPlaneName = "skquad-control-plane"
	// wakeRequestedAtAnnotation (S-452) carries the outbox event insert time
	// on an activated Agent CR; the operator's scale-decision log line reads
	// it to report insert->decision latency. Keep in sync with the operator's
	// agentWakeRequestedAtAnnotation constant.
	wakeRequestedAtAnnotation = "skquad.io/wake-requested-at"
	k8sRefPrefix              = "k8s://"
	managedByLabel            = "app.kubernetes.io/managed-by"
)

// CRWriter writes Squad and Agent custom resources through the Kubernetes API.
type CRWriter struct {
	baseURL         string
	namespace       string
	groupVersion    string
	agentImage      string
	controlPlaneURL string
	llmGatewayURL   string
	// storageClass is platform-admin only (S-138/S-135 portability rule):
	// empty means storageClassName is omitted from spec.storage so the
	// cluster default applies. defaultStorageSize backsfills an empty
	// agent.StorageSize (matches the CRD default "2Gi").
	storageClass       string
	defaultStorageSize string
	// agentFlavors (S-294) resolves an agent's flavor name to its
	// admin-approved image. A missing entry (including "base") falls
	// back to agentImage — the platform default. The map is deployment
	// config (SKQUAD_AGENT_FLAVORS), never tenant input.
	agentFlavors map[string]string
	// agentFlavorResources (GP-0) resolves a flavor name to its pod
	// resource class; empty/missing = operator platform default tier.
	// agentDefaultFlavor (GP-0) is what an UNSET agent flavor resolves
	// to ("base" unless SKQUAD_AGENT_DEFAULT_FLAVOR raises it, e.g. to
	// "full" on a build-agent platform). Toolchain capability only —
	// never authorization (flavor map stays the allowlist, S-294).
	agentFlavorResources map[string]config.FlavorResources
	agentDefaultFlavor   string
	token                string
	client               *http.Client
}

// NewCRWriter creates a Kubernetes REST writer from config.
func NewCRWriter(cfg *config.Config) (*CRWriter, error) {
	token, err := os.ReadFile(cfg.K8sTokenFile)
	if err != nil {
		return nil, fmt.Errorf("kube: read token: %w", err)
	}
	client, err := newK8sHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	return &CRWriter{
		baseURL:              strings.TrimRight(cfg.K8sAPIBase, "/"),
		namespace:            cfg.K8sNamespace,
		groupVersion:         cfg.K8sGroupVersion,
		agentImage:           cfg.AgentImage,
		controlPlaneURL:      cfg.ControlPlaneURL,
		llmGatewayURL:        cfg.LLMGatewayURL,
		storageClass:         strings.TrimSpace(cfg.StorageClass),
		defaultStorageSize:   strings.TrimSpace(cfg.DefaultAgentStorageSize),
		agentFlavors:         cfg.AgentFlavors,
		agentFlavorResources: cfg.AgentFlavorResources,
		agentDefaultFlavor:   cfg.AgentDefaultFlavor,
		token:                strings.TrimSpace(string(token)),
		client:               client,
	}, nil
}

func (w *CRWriter) UpsertSquad(ctx context.Context, squad *domain.Squad) error {
	body := map[string]any{
		"apiVersion": w.groupVersion,
		"kind":       "Squad",
		"metadata": map[string]any{
			"name":      squadCRName(squad.ID),
			"namespace": w.namespace,
			"labels": map[string]string{
				managedByLabel:       controlPlaneName,
				"skquad.io/squad-id": squad.ID,
			},
		},
		"spec": map[string]any{
			"squadId":        squad.ID,
			"ownerRef":       squad.OwnerID,
			"namespace":      squad.Namespace,
			"mission":        squad.Mission,
			"operatingModel": rawJSON(squad.OperatingModel, map[string]any{}),
			"status":         squad.Status,
		},
	}
	return w.apply(ctx, "squads", squadCRName(squad.ID), body)
}

func (w *CRWriter) DeleteSquad(ctx context.Context, squad *domain.Squad) error {
	return w.delete(ctx, "squads", squadCRName(squad.ID))
}

// resolveAgentImage maps an agent's flavor to its image (S-294).
// Unknown/unset flavors (and "base") resolve to the platform default
// agentImage, so an agent can never steer the CR toward an arbitrary
// image: the flavor map IS the allowlist. Precedence note: an explicit
// admin edit of the CR's spec.image wins until the next upsert rewrites
// it from the flavor — free-form image choice stays admin-only.
func (w *CRWriter) resolveAgentImage(flavor string) string {
	if img, ok := w.agentFlavors[w.normalizeFlavor(flavor)]; ok && img != "" {
		return img
	}
	return w.agentImage
}

// normalizeFlavor (GP-0) maps an UNSET flavor to the deployment's default
// flavor ("base" unless SKQUAD_AGENT_DEFAULT_FLAVOR raises it). An
// explicit "base" stays base; unknown names pass through so
// resolveAgentImage keeps its unknown→platform-default fallback.
func (w *CRWriter) normalizeFlavor(flavor string) string {
	if strings.TrimSpace(flavor) == "" && w.agentDefaultFlavor != "" {
		return w.agentDefaultFlavor
	}
	return domain.NormalizeAgentFlavor(flavor)
}

// resolveAgentResources (GP-0) maps a flavor to its resource class.
// ok=false when no tier is configured — the CR then carries no resource
// fields and the operator applies its platform default (S-287 chain).
func (w *CRWriter) resolveAgentResources(flavor string) (config.FlavorResources, bool) {
	res, ok := w.agentFlavorResources[w.normalizeFlavor(flavor)]
	if !ok {
		return config.FlavorResources{}, false
	}
	if res.CPURequest == "" && res.MemoryRequest == "" && res.CPULimit == "" && res.MemoryLimit == "" {
		return config.FlavorResources{}, false
	}
	return res, true
}

func (w *CRWriter) UpsertAgent(ctx context.Context, agent *domain.Agent, identity *domain.AgentIdentity) error {
	spec := map[string]any{
		"agentId":      agent.ID,
		"squadId":      agent.SquadID,
		"role":         agent.Role,
		"systemPrompt": agent.SystemPrompt,
		// defaultModel carries the bound AI Model's model_name, resolved by
		// the outbox worker (WP5). WP8 step-4 cutover: binding-derived only —
		// the legacy free-text agents.default_model is NO LONGER a fallback.
		// Unbound agents get an empty model and surface at the runtime as
		// "SKQUAD_DEFAULT_MODEL is required" instead of silently serving a
		// stale free-text value. The legacy defaultProviderId field is gone.
		"defaultModel":      strings.TrimSpace(agent.AIModelName),
		"aiModelId":         agent.AIModelID,
		"fallbackAiModelId": agent.FallbackAIModelID,
		"image":             w.resolveAgentImage(agent.Flavor),
		"permissions":       rawJSON(agent.Permissions, []any{}),
		"idleTimeout":       fmt.Sprintf("%ds", agent.IdleTimeoutSec),
		// S-178: per-agent reasoning effort; the operator injects it as
		// SKQUAD_THINKING_LEVEL and the runtime maps it to the LLM
		// request's reasoning_effort parameter.
		"thinkingLevel": agent.ThinkingLevel,
		// S-438: the bound model's accepted reasoning_effort values,
		// comma-joined ("" = model has no thinking knob). The operator
		// injects it as SKQUAD_MODEL_THINKING_LEVELS; the runtime only
		// emits reasoning_effort when the agent's level is in this set.
		"modelThinkingLevels": strings.Join(agent.ModelThinkingLevels, ","),
		"desiredActive":       agent.Status == domain.AgentBusy,
	}
	// S-298: per-agent task-subagent turn budget. Emitted only when set;
	// absent means "inherit the platform default" — the operator then
	// injects SKQUAD_TASK_SUBAGENT_MAX_TURNS from its own
	// SKQUAD_AGENT_TASK_SUBAGENT_MAX_TURNS (default 128).
	if agent.TaskSubagentMaxTurns != nil && *agent.TaskSubagentMaxTurns > 0 {
		spec["taskSubagentMaxTurns"] = *agent.TaskSubagentMaxTurns
	}
	// S-439: per-agent chat tool budget, emitted only when set; absent
	// means the operator's platform default (SKQUAD_AGENT_CHAT_MAX_TOOL_STEPS).
	if agent.ChatMaxToolSteps != nil && *agent.ChatMaxToolSteps > 0 {
		spec["chatMaxToolSteps"] = *agent.ChatMaxToolSteps
	}
	// GP-0: per-flavor pod resource class. Emitted only when the flavor
	// has a tier configured; absent = operator platform default (S-287).
	if res, ok := w.resolveAgentResources(agent.Flavor); ok {
		if res.CPURequest != "" {
			spec["resourceCpuRequest"] = res.CPURequest
		}
		if res.MemoryRequest != "" {
			spec["resourceMemoryRequest"] = res.MemoryRequest
		}
		if res.CPULimit != "" {
			spec["resourceCpuLimit"] = res.CPULimit
		}
		if res.MemoryLimit != "" {
			spec["resourceMemoryLimit"] = res.MemoryLimit
		}
	}
	// S-156: deterministic Deployment name (skquad-<owner>-agent-<agent>).
	// Older agents without one keep the operator's CR-name fallback.
	if strings.TrimSpace(agent.DeploymentName) != "" {
		spec["deploymentName"] = agent.DeploymentName
	}
	// Durable workspace PVC (S-138) + optional identity/workspace secrets
	// and platform URLs — all conditionally-emitted fields live in the
	// helper so UpsertAgent stays readable.
	w.applyOptionalAgentSpecFields(spec, agent, identity)
	body := map[string]any{
		"apiVersion": w.groupVersion,
		"kind":       "Agent",
		"metadata": map[string]any{
			"name":      agentCRName(agent.ID),
			"namespace": w.namespace,
			"labels": map[string]string{
				managedByLabel:       controlPlaneName,
				"skquad.io/agent-id": agent.ID,
				"skquad.io/squad-id": agent.SquadID,
			},
		},
		"spec": spec,
	}
	// S-452: when this write activates the agent, mirror the outbox event's
	// insert time onto the CR so the operator's scale-decision log line can
	// report insert->decision latency. Absent otherwise (and for writers on
	// older control-planes that never set it) — the operator treats a
	// missing annotation as "wake age unknown", never an error.
	if active, _ := spec["desiredActive"].(bool); active && agent.WakeRequestedAt != nil && !agent.WakeRequestedAt.IsZero() {
		metadata := body["metadata"].(map[string]any)
		metadata["annotations"] = map[string]string{
			wakeRequestedAtAnnotation: agent.WakeRequestedAt.UTC().Format(time.RFC3339Nano),
		}
	}
	return w.apply(ctx, "agents", agentCRName(agent.ID), body)
}

// applyOptionalAgentSpecFields adds every conditionally-emitted Agent
// CR spec field: the durable workspace PVC (S-138, with the S-261
// friendly PVC name), platform URLs, identity secret refs, and
// workspace secret mounts. Emitted-only-when-set semantics are
// preserved exactly.
func (w *CRWriter) applyOptionalAgentSpecFields(spec map[string]any, agent *domain.Agent, identity *domain.AgentIdentity) {
	// Durable workspace PVC (S-138): emitted only when the agent opted in.
	// storageClass rides along solely when the platform set it; the CRD
	// defaults size to 2Gi when empty, so we resolve the default here for
	// an explicit, reviewable payload.
	if agent.StorageEnabled {
		spec["storage"] = agentStorageSpec(agent.StorageSize, w.defaultStorageSize, w.storageClass)
		// S-261: friendly workspace PVC name fixed at agent creation
		// (<owner>-<squad>-<agent>-workspace-<guid>). Emitted only with
		// storage enabled; agents without a persisted name (pre-S-261)
		// keep the operator's legacy agent-<cr-name>-workspace fallback.
		if name := strings.TrimSpace(agent.WorkspacePVCName); name != "" {
			spec["workspacePVCName"] = name
		}
	}
	if w.controlPlaneURL != "" {
		spec["controlPlaneUrl"] = w.controlPlaneURL
	}
	if w.llmGatewayURL != "" {
		spec["llmGatewayUrl"] = w.llmGatewayURL
	}
	applyIdentitySecrets(spec, identity)
	if len(agent.WorkspaceSecrets) > 0 {
		spec["workspaceSecrets"] = workspaceSecretsSpec(agent.WorkspaceSecrets)
	}
	// S-375: an empty object asks the operator for a dedicated browser
	// pod. Absent means none (and the operator removes any it made). The
	// outbox worker sets BrowserPod only in per-agent mode.
	if agent.BrowserPod {
		spec["browser"] = browserPodSpec(agent)
	}
}

// applyIdentitySecrets names the agent's credential and virtual-key
// Secrets, when its identity has them.
func applyIdentitySecrets(spec map[string]any, identity *domain.AgentIdentity) {
	if identity == nil {
		return
	}
	if secretName := secretNameFromRef(identity.CredentialRef); secretName != "" {
		spec["credentialSecret"] = secretName
	}
	if secretName := secretNameFromRef(identity.VirtualKeyRef); secretName != "" {
		spec["virtualKeySecret"] = secretName
	}
}

func workspaceSecretsSpec(secrets []domain.WorkspaceSecret) []map[string]any {
	ws := make([]map[string]any, 0, len(secrets))
	for _, s := range secrets {
		ws = append(ws, map[string]any{
			"resourceId": s.ResourceID,
			"secretName": s.SecretName,
		})
	}
	return ws
}

// browserPodSpec: the epoch is the last chat reset, so a new one makes the
// operator replace the browser pod and nothing from earlier chats
// survives in it (docs/browser-per-agent.md §3.6).
func browserPodSpec(agent *domain.Agent) map[string]any {
	browser := map[string]any{}
	if !agent.ChatResetAt.IsZero() {
		browser["epoch"] = agent.ChatResetAt.UTC().Format(time.RFC3339Nano)
	}
	return browser
}

func (w *CRWriter) DeleteAgent(ctx context.Context, agent *domain.Agent) error {
	return w.delete(ctx, "agents", agentCRName(agent.ID))
}

func (w *CRWriter) WriteAgentCredential(ctx context.Context, credentialRef string, agentID string, token string) error {
	namespace, name := secretTargetFromRef(credentialRef)
	if namespace == "" || name == "" {
		return fmt.Errorf("kube: invalid agent credential ref %q", credentialRef)
	}
	body := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels": map[string]string{
				managedByLabel:       controlPlaneName,
				"skquad.io/agent-id": agentID,
			},
		},
		"type": "Opaque",
		"data": map[string]string{
			"token": base64.StdEncoding.EncodeToString([]byte(token)),
		},
	}
	return w.applyCore(ctx, "secrets", namespace, name, body)
}

func (w *CRWriter) DeleteAgentCredential(ctx context.Context, credentialRef string) error {
	namespace, name := secretTargetFromRef(credentialRef)
	if namespace == "" || name == "" {
		return nil
	}
	return w.deleteCore(ctx, "secrets", namespace, name)
}

func (w *CRWriter) apply(ctx context.Context, plural, name string, body map[string]any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("kube: marshal %s/%s: %w", plural, name, err)
	}
	url := fmt.Sprintf("%s/apis/%s/namespaces/%s/%s/%s?fieldManager=skquad-control-plane&force=true",
		w.baseURL, w.groupVersion, w.namespace, plural, name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("kube: build apply request: %w", err)
	}
	req.Header.Set("Authorization", bearerPrefix+w.token)
	req.Header.Set("Content-Type", "application/apply-patch+yaml")

	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("kube: apply %s/%s: %w", plural, name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kube: apply %s/%s: %s: %s", plural, name, resp.Status, responseSnippet(resp.Body))
	}
	return nil
}

func (w *CRWriter) applyCore(ctx context.Context, plural, namespace, name string, body map[string]any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("kube: marshal %s/%s: %w", plural, name, err)
	}
	url := fmt.Sprintf("%s/api/v1/namespaces/%s/%s/%s?fieldManager=skquad-control-plane&force=true",
		w.baseURL, namespace, plural, name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("kube: build apply request: %w", err)
	}
	req.Header.Set("Authorization", bearerPrefix+w.token)
	req.Header.Set("Content-Type", "application/apply-patch+yaml")

	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("kube: apply %s/%s: %w", plural, name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kube: apply %s/%s: %s: %s", plural, name, resp.Status, responseSnippet(resp.Body))
	}
	return nil
}

func (w *CRWriter) delete(ctx context.Context, plural, name string) error {
	url := fmt.Sprintf("%s/apis/%s/namespaces/%s/%s/%s", w.baseURL, w.groupVersion, w.namespace, plural, name)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return fmt.Errorf("kube: build delete request: %w", err)
	}
	req.Header.Set("Authorization", bearerPrefix+w.token)

	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("kube: delete %s/%s: %w", plural, name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kube: delete %s/%s: %s: %s", plural, name, resp.Status, responseSnippet(resp.Body))
	}
	return nil
}

func (w *CRWriter) deleteCore(ctx context.Context, plural, namespace, name string) error {
	url := fmt.Sprintf("%s/api/v1/namespaces/%s/%s/%s", w.baseURL, namespace, plural, name)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return fmt.Errorf("kube: build delete request: %w", err)
	}
	req.Header.Set("Authorization", bearerPrefix+w.token)

	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("kube: delete %s/%s: %w", plural, name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kube: delete %s/%s: %s: %s", plural, name, resp.Status, responseSnippet(resp.Body))
	}
	return nil
}

// agentDefaultModel was removed in the WP8 step-4 cutover: the CR's
// defaultModel is now derived exclusively from the resolved AI Model
// binding (agent.AIModelName), never from the legacy free-text
// agents.default_model.

// agentStorageSpec builds the Agent CR spec.storage block (S-135 shape)
// from the agent's persisted size plus platform defaults. Keys with an
// empty value are omitted so the CRD/operator defaults apply.
func agentStorageSpec(size, defaultSize, storageClass string) map[string]any {
	out := map[string]any{"enabled": true}
	if s := firstNonEmpty(size, defaultSize); s != "" {
		out["size"] = s
	}
	if storageClass != "" {
		out["storageClass"] = storageClass
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func rawJSON(raw json.RawMessage, fallback any) any {
	if len(raw) == 0 {
		return fallback
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return fallback
	}
	return out
}

func responseSnippet(r io.Reader) string {
	body, _ := io.ReadAll(io.LimitReader(r, 2048))
	return strings.TrimSpace(string(body))
}

func squadCRName(id string) string {
	return "squad-" + id
}

func agentCRName(id string) string {
	return "agent-" + id
}

func secretNameFromRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, k8sRefPrefix) {
		parts := strings.Split(strings.TrimPrefix(ref, k8sRefPrefix), "/")
		if len(parts) >= 2 {
			return parts[len(parts)-1]
		}
		return ""
	}
	if strings.Contains(ref, "://") || strings.Contains(ref, "/") {
		return ""
	}
	return ref
}

func secretTargetFromRef(ref string) (string, string) {
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, k8sRefPrefix) {
		return "", ""
	}
	parts := strings.Split(strings.TrimPrefix(ref, k8sRefPrefix), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return parts[0], parts[1]
}
