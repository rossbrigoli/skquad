// Package v1 defines the skquad.io/v1 custom resources (Squad, Agent).
// See docs/deployment-operator.md §2.
package v1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// Group is the Kubernetes API group for skquad custom resources.
	Group = "skquad.io"
	// Version is the Kubernetes API version for skquad custom resources.
	Version = "v1"
)

var (
	// GroupVersion identifies the skquad Kubernetes API.
	GroupVersion = schema.GroupVersion{Group: Group, Version: Version}
	// SchemeBuilder registers skquad API types with a Kubernetes scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)
	// AddToScheme registers skquad API types with a Kubernetes scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(GroupVersion, &Squad{}, &SquadList{}, &Agent{}, &AgentList{})
	metav1.AddToGroupVersion(scheme, GroupVersion)
	return nil
}

// SquadEgress is the parsed shape of SquadSpec.OperatingModel's "egress"
// key. It declares the extra outbound destinations granted to pods in the
// squad namespace beyond the platform defaults (DNS + api-server +
// llm-gateway). Everything else stays denied by default-deny.
type SquadEgress struct {
	Allow []EgressGrant `json:"allow,omitempty"`
}

// EgressGrant is one allowed outbound destination. CIDR must be valid
// CIDR notation; invalid grants fail reconciliation closed (no policy is
// widened). Ports default to all TCP/UDP ports when empty.
type EgressGrant struct {
	CIDR        string   `json:"cidr"`
	Except      []string `json:"except,omitempty"`
	Ports       []int    `json:"ports,omitempty"`
	Description string   `json:"description,omitempty"`
}

// SquadSpec declares the desired state for a squad namespace and base
// resources.
type SquadSpec struct {
	SquadID        string               `json:"squadId"`
	OwnerRef       string               `json:"ownerRef"`
	Namespace      string               `json:"namespace,omitempty"`
	Mission        string               `json:"mission,omitempty"`
	OperatingModel apiextensionsv1.JSON `json:"operatingModel,omitempty"`
	Status         string               `json:"status,omitempty"`
}

// SquadStatus reports reconciliation state for a Squad.
type SquadStatus struct {
	Namespace  string             `json:"namespace,omitempty"`
	Ready      bool               `json:"ready,omitempty"`
	Phase      string             `json:"phase,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	UpdatedAt  metav1.Time        `json:"updatedAt,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Squad is the custom resource the operator reconciles into a squad namespace.
type Squad struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SquadSpec   `json:"spec,omitempty"`
	Status SquadStatus `json:"status,omitempty"`
}

// SquadList is a list of Squad resources.
type SquadList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Squad `json:"items"`
}

// AgentSpec declares the desired state for an agent Deployment.
type AgentSpec struct {
	AgentID string `json:"agentId"`
	SquadID string `json:"squadId"`
	Role    string `json:"role,omitempty"`
	// Deprecated (S-147/WP6): no longer injected into the agent pod as
	// SKQUAD_AGENT_SYSTEM_PROMPT. The runtime fetches the composed
	// four-tier prompt from the control plane at wake (ADR-0011 D4).
	// Field retained one release for backward compatibility, then removed.
	SystemPrompt string `json:"systemPrompt,omitempty"`
	// DefaultModel carries the RESOLVED bound AI Model's model_name
	// (control-plane CR writer, WP5 + WP8 step-4 cutover). It is no longer
	// populated from the legacy free-text agents.default_model, and the
	// legacy defaultProviderId field has been removed from the CR entirely.
	DefaultModel string `json:"defaultModel,omitempty"`
	// AIModelID is the bound primary AI Model (ADR-0010 D4). Injected into
	// the runtime as SKQUAD_AI_MODEL_ID so the agent's binding is visible
	// downstream of the control plane (WP5).
	AIModelID string `json:"aiModelId,omitempty"`
	// FallbackAIModelID is the optional failover model (ADR-0010 D4/D6).
	// Injected as SKQUAD_FALLBACK_MODEL_ID. The runtime only OBSERVES
	// this binding; failover itself is executed by the gateway (D6).
	FallbackAIModelID string `json:"fallbackAiModelId,omitempty"`
	Image             string `json:"image"`
	// DeploymentName (S-156) is the deterministic Deployment name chosen by
	// the control plane: skquad-<owner>-agent-<agent-name>. When empty the
	// operator falls back to the CR name (pre-S-156 agents).
	DeploymentName string `json:"deploymentName,omitempty"`
	// WorkspacePVCName (S-261) is the durable workspace PVC name chosen by
	// the control plane at agent creation:
	// <owner>-<squad>-<agent>-workspace-<agent-guid>. When non-empty the
	// operator uses it verbatim for the PVC, the pod claim and the delete
	// path; when empty (pre-S-261 CRs) it falls back to the legacy
	// agent-<cr-name>-workspace derivation. Fixed at creation — never
	// renamed under a live volume.
	WorkspacePVCName string               `json:"workspacePVCName,omitempty"`
	CredentialSecret string               `json:"credentialSecret,omitempty"`
	VirtualKeySecret string               `json:"virtualKeySecret,omitempty"`
	ControlPlaneURL  string               `json:"controlPlaneUrl,omitempty"`
	LLMGatewayURL    string               `json:"llmGatewayUrl,omitempty"`
	Permissions      apiextensionsv1.JSON `json:"permissions,omitempty"`
	WorkspaceSecrets []WorkspaceSecret    `json:"workspaceSecrets,omitempty"`
	IdleTimeout      string               `json:"idleTimeout,omitempty"`
	// ThinkingLevel (S-178) is the per-agent reasoning effort
	// ("low"|"medium"|"high"; empty = provider default). Injected into the
	// runtime as SKQUAD_THINKING_LEVEL.
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
	// ModelThinkingLevels (S-438) is the bound AI Model's accepted
	// reasoning_effort values, comma-joined ("" = no thinking knob).
	// Injected as SKQUAD_MODEL_THINKING_LEVELS so the runtime never sends
	// reasoning_effort to a model that rejects it.
	ModelThinkingLevels string `json:"modelThinkingLevels,omitempty"`
	// TaskSubagentMaxTurns (S-298) is the per-agent turn budget for the
	// nested task-subagent that executes claimed tasks. 0/unset = inherit
	// the platform default (the operator's own env
	// SKQUAD_AGENT_TASK_SUBAGENT_MAX_TURNS, default 128). When >0 it is
	// injected as SKQUAD_TASK_SUBAGENT_MAX_TURNS, overriding the platform
	// default for this agent only.
	TaskSubagentMaxTurns int `json:"taskSubagentMaxTurns,omitempty"`
	// ChatMaxToolSteps (S-439) is the per-agent cap on model steps in one
	// chat reply. 0/unset = inherit the platform default (the operator's
	// own env SKQUAD_AGENT_CHAT_MAX_TOOL_STEPS, default 8). When >0 it is
	// injected as SKQUAD_CHAT_MAX_TOOL_STEPS for this agent only.
	ChatMaxToolSteps int `json:"chatMaxToolSteps,omitempty"`
	// Resources (GP-0): per-flavor pod resource class resolved by the
	// control plane from SKQUAD_AGENT_FLAVOR_RESOURCES. Flat quantity
	// strings; any empty value falls through the S-287 chain
	// (ConfigMap override → operator env → built-in default). A bad
	// quantity is ignored, never fatal — scheduling must not wedge.
	ResourceCPURequest    string `json:"resourceCpuRequest,omitempty"`
	ResourceMemoryRequest string `json:"resourceMemoryRequest,omitempty"`
	ResourceCPULimit      string `json:"resourceCpuLimit,omitempty"`
	ResourceMemoryLimit   string `json:"resourceMemoryLimit,omitempty"`
	DesiredActive         bool   `json:"desiredActive"`
	// Storage declares a durable per-agent workspace PVC (S-135). When
	// nil or disabled the agent runs without persistent workspace, exactly
	// as before. PORTABILITY RULE: StorageClass is optional and NEVER
	// defaulted to a concrete provisioner — an empty storageClass omits
	// storageClassName from the PVC so Kubernetes uses the cluster
	// default (works on OpenShift/EKS/GKE/any flavour).
	Storage *AgentStorage `json:"storage,omitempty"`
	// Browser asks for a dedicated browser pod for this agent (S-375,
	// docs/browser-per-agent.md). The control plane sets it, as an empty
	// object, only when per-agent browser pods are enabled and the agent
	// holds an active browser grant. Nil means no browser pod: the
	// operator removes any it created.
	Browser *AgentBrowserSpec `json:"browser,omitempty"`
}

// Agent phases reported in AgentStatus.Phase. The CRD keeps phase a free
// string, so a new value never needs a schema change.
const (
	AgentPhaseReady       = "Ready"
	AgentPhaseProgressing = "Progressing"
	// AgentPhaseOrphaned (S-377): no Squad resource matches the agent's
	// squadId and the squad namespace is gone or being deleted. The
	// operator creates and deletes nothing for the agent; removing the CR
	// is left to a person.
	AgentPhaseOrphaned = "Orphaned"
)

// AgentBrowserSpec is the per-agent browser request (S-375). Platform
// config (image, resources, ports) comes from the operator's environment,
// never from the CR.
type AgentBrowserSpec struct {
	// Epoch is the agent's last chat reset (RFC 3339), set by the control
	// plane. The operator copies it to a pod-template annotation, so a new
	// epoch replaces the browser pod. Empty: never reset.
	Epoch string `json:"epoch,omitempty"`
}

// Browser pod phases reported in AgentStatus.Browser.Phase (S-375).
const (
	BrowserPhaseOnline   = "Online"
	BrowserPhaseStarting = "Starting"
	BrowserPhaseAsleep   = "Asleep"
	BrowserPhaseError    = "Error"
)

// AgentBrowserStatus reports the agent's browser pod (S-375). Absent when
// the agent has no browser pod.
type AgentBrowserStatus struct {
	// Phase is one of the BrowserPhase* constants.
	Phase string `json:"phase,omitempty"`
	// Reason is a short machine-readable cause for Starting or Error: one
	// of quota, image, crashloop, config or unknown
	// (docs/browser-per-agent.md §2). The CP maps any other value to unknown.
	Reason string `json:"reason,omitempty"`
	// Ready is true when the browser Deployment has a ready replica.
	Ready bool `json:"ready,omitempty"`
	// IdleSince is when the agent stopped being desired active; the
	// browser scales to zero after the browser idle cap. Leases do not
	// clear it.
	IdleSince *metav1.Time `json:"idleSince,omitempty"`
	// ObservedAt is when the operator last confirmed this state. It is
	// refreshed at least every minute while a browser exists; the control
	// plane treats an older status as unknown.
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`
}

// AgentStorage configures the per-agent durable workspace PVC (S-135).
type AgentStorage struct {
	// Enabled turns the per-agent workspace PVC on. Default false for
	// backward compatibility.
	Enabled bool `json:"enabled,omitempty"`
	// Size is a Kubernetes resource quantity string for the PVC request.
	// Defaults to "2Gi" when empty.
	Size string `json:"size,omitempty"`
	// StorageClass is OPTIONAL. Empty means "use the cluster default":
	// storageClassName is omitted entirely from the PVC. The operator
	// never hardcodes a StorageClass anywhere.
	StorageClass string `json:"storageClass,omitempty"`
	// MountPath is where the PVC mounts in the agent container. Defaults
	// to "/workspace" when empty.
	MountPath string `json:"mountPath,omitempty"`
}

// WorkspaceSecret maps a granted git workspace (registry resource id) to the
// name of a Secret in the agent namespace holding its HTTPS token under the
// key "token". The operator mounts it at
// /var/run/skquad/workspaces/<resourceId>/token.
type WorkspaceSecret struct {
	ResourceID string `json:"resourceId"`
	SecretName string `json:"secretName"`
}

// AgentStatus reports reconciliation state for an Agent.
type AgentStatus struct {
	ReadyDeployment string `json:"readyDeployment,omitempty"`
	// WorkloadNamespace is the namespace the Deployment and pods live in
	// (the squad namespace). The control-plane reads it to exec into
	// agent pods without needing cluster-wide pod list rights.
	WorkloadNamespace string             `json:"workloadNamespace,omitempty"`
	Replicas          int32              `json:"replicas,omitempty"`
	Ready             bool               `json:"ready,omitempty"`
	Phase             string             `json:"phase,omitempty"`
	Reason            string             `json:"reason,omitempty"`
	IdleSince         metav1.Time        `json:"idleSince,omitempty"`
	UpdatedAt         metav1.Time        `json:"updatedAt,omitempty"`
	Conditions        []metav1.Condition `json:"conditions,omitempty"`
	// Browser is the S-375 per-agent browser pod state.
	Browser *AgentBrowserStatus `json:"browser,omitempty"`
}

// Agent is the custom resource the operator reconciles into an agent
// Deployment inside its squad namespace.
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec,omitempty"`
	Status AgentStatus `json:"status,omitempty"`
}

// AgentList is a list of Agent resources.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Agent `json:"items"`
}

// DeepCopyObject implements runtime.Object.
func (in *Squad) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(Squad)
	*out = *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec.OperatingModel = cloneJSON(in.Spec.OperatingModel)
	out.Status.Conditions = append([]metav1.Condition(nil), in.Status.Conditions...)
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *SquadList) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(SquadList)
	*out = *in
	out.ListMeta = in.ListMeta
	out.Items = append([]Squad(nil), in.Items...)
	for i := range out.Items {
		copied := out.Items[i].DeepCopyObject().(*Squad)
		out.Items[i] = *copied
	}
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *Agent) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(Agent)
	*out = *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec.Permissions = cloneJSON(in.Spec.Permissions)
	if in.Spec.Storage != nil {
		out.Spec.Storage = new(AgentStorage)
		*out.Spec.Storage = *in.Spec.Storage
	}
	if in.Spec.WorkspaceSecrets != nil {
		out.Spec.WorkspaceSecrets = append([]WorkspaceSecret(nil), in.Spec.WorkspaceSecrets...)
	}
	if in.Spec.Browser != nil {
		out.Spec.Browser = new(AgentBrowserSpec)
		*out.Spec.Browser = *in.Spec.Browser
	}
	out.Status.Conditions = append([]metav1.Condition(nil), in.Status.Conditions...)
	if in.Status.Browser != nil {
		out.Status.Browser = new(AgentBrowserStatus)
		*out.Status.Browser = *in.Status.Browser
		if in.Status.Browser.IdleSince != nil {
			out.Status.Browser.IdleSince = in.Status.Browser.IdleSince.DeepCopy()
		}
		if in.Status.Browser.ObservedAt != nil {
			out.Status.Browser.ObservedAt = in.Status.Browser.ObservedAt.DeepCopy()
		}
	}
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *AgentList) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(AgentList)
	*out = *in
	out.ListMeta = in.ListMeta
	out.Items = append([]Agent(nil), in.Items...)
	for i := range out.Items {
		copied := out.Items[i].DeepCopyObject().(*Agent)
		out.Items[i] = *copied
	}
	return out
}

func cloneJSON(in apiextensionsv1.JSON) apiextensionsv1.JSON {
	if len(in.Raw) == 0 {
		return apiextensionsv1.JSON{}
	}
	return apiextensionsv1.JSON{Raw: append([]byte(nil), in.Raw...)}
}
