package controller

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	skquadv1 "github.com/rossbrigoli/skquad/operator/internal/api/v1"
)

const (
	agentContainerName = "agent"
	agentFinalizer     = "skquad.io/agent-cleanup"
	defaultAgentImage  = "skquad/agent-runtime:0.1.0"
	credentialsMount   = "/var/run/skquad/credentials" // #nosec G101 -- mount path, not a credential
	workspacesMount    = "/var/run/skquad/workspaces"
	runtimeHTTPPort    = int32(8080)
	// Volume names for the credential / virtual-key Secret mounts
	// (S-126 / S1192: single source of truth).
	volumeAgentCredential = "agent-credential" // #nosec G101 -- Kubernetes volume name, not a credential value.
	volumeAgentVirtualKey = "agent-virtual-key"
	// virtualKeyMountPath is where the virtual-key Secret is mounted, and
	// the value of SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH when it is (S-393).
	virtualKeyMountPath = credentialsMount + "/llm-gateway" // #nosec G101 -- mount path, not a credential
	// workspaceVolumeName is the pod volume backing the per-agent durable
	// workspace PVC (S-135).
	workspaceVolumeName       = "workspace"
	defaultWorkspaceSize      = "2Gi"
	defaultWorkspaceMountPath = "/workspace"
	// RetainPVCKeepAnnotation on an Agent CR (value "true") keeps the
	// agent's workspace PVC when the Agent is deleted (S-135 retain
	// policy). Without it, agent deletion cleans the PVC up with the
	// Deployment via the agent finalizer.
	RetainPVCKeepAnnotation = "skquad.io/retain-pvc"
	// LabelAgentID links a Deployment back to its Agent identity.
	LabelAgentID = "skquad.io/agent-id"
	// LabelWorkspacePVC marks a PVC as a platform-managed per-agent
	// workspace claim (S-139). The orphan GC only ever considers PVCs
	// carrying this label inside squad namespaces — nothing else.
	LabelWorkspacePVC = "skquad.io/workspace-pvc"
	// envMaxAgentStorage overrides the platform-wide per-agent storage
	// cap enforced at operator admission (S-139). Defense in depth: the
	// API validates too, but a directly-applied CR must not conjure an
	// oversized PVC.
	envMaxAgentStorage = "SKQUAD_MAX_AGENT_STORAGE"
	// defaultMaxAgentStorage mirrors the control-plane default
	// (SKQUAD_MAX_AGENT_STORAGE, "10Gi").
	defaultMaxAgentStorage = "10Gi"
	// readinessRequeue keeps the operator re-checking an agent whose pod is
	// not ready yet (S-104). Without it a DesiredActive agent that never
	// becomes ready is never revisited.
	readinessRequeue = 10 * time.Second

	// netpolGuardContainerName is the blocking init-container that gates
	// agent workload startup on CONFIRMED egress enforcement (TG-9 slice
	// B, startup-race mitigation for drill finding 1: a ~1-3s window
	// where freshly-scheduled pods could reach the internet before
	// NetworkPolicy programming caught up).
	netpolGuardContainerName = "netpol-guard"
	// Guard env knobs (set by the chart on the operator Deployment; see
	// charts/skquad/templates/operator-deployment.yaml).
	envNetpolGuardEnabled         = "SKQUAD_NETPOL_GUARD_ENABLED"
	envNetpolGuardCanaryURL       = "SKQUAD_NETPOL_GUARD_CANARY_URL"
	envNetpolGuardProbeIntervalMS = "SKQUAD_NETPOL_GUARD_PROBE_INTERVAL_MS"
	envNetpolGuardMaxWaitSeconds  = "SKQUAD_NETPOL_GUARD_MAX_WAIT_SECONDS"
	envNetpolGuardRequiredProbes  = "SKQUAD_NETPOL_GUARD_REQUIRED_BLOCKED_PROBES"
	envNetpolGuardImage           = "SKQUAD_NETPOL_GUARD_IMAGE"
	// defaultNetpolGuardImage matches the security-drill curl image
	// (scripts/security-drills/lib.sh) — alpine/busybox: sh + curl +
	// fractional sleep.
	defaultNetpolGuardImage = "curlimages/curl:8.10.1"
)

// netpolGuardScript is the POSIX-sh probe loop run by the netpol-guard
// init-container. Semantics (TG-9 slice B deliverable 3):
//   - curl exit 0 means a FULL HTTP response arrived (any status code,
//     TLS handshake succeeded) => the canary was REACHED => the pod is
//     NOT blocked => reset the consecutive counter. HTTP error statuses
//     (4xx/5xx) count as REACHED because reaching them proves internet
//     connectivity past the policy boundary.
//   - Non-zero curl exit (7 refused, 28 timeout, 5/6 unreachable/DNS
//     blocked) is a connection-level failure => canary BLOCKED.
//   - requiredBlockedProbes CONSECUTIVE blocked probes => enforcement
//     confirmed => exit 0 and the agent container starts.
//   - maxWaitSeconds exceeded without confirmation => exit 1: FAIL-CLOSED,
//     the agent workload never starts (visible as Init:Error in pod status).
//
// Logs counts/status only — no secrets, no response bodies.
const netpolGuardScript = `set -u
canary="$NETPOL_GUARD_CANARY_URL"
required="$NETPOL_GUARD_REQUIRED_BLOCKED_PROBES"
max_wait="$NETPOL_GUARD_MAX_WAIT_SECONDS"
interval="$NETPOL_GUARD_PROBE_INTERVAL_SECONDS"
deadline=$(( $(date +%s) + max_wait ))
blocked=0
echo "netpol-guard: awaiting egress enforcement (need $required consecutive blocked probes, max ${max_wait}s)"
while [ "$(date +%s)" -lt "$deadline" ]; do
  if curl -s -o /dev/null --max-time 2 "$canary"; then
    blocked=0
    echo "netpol-guard: canary REACHED (full HTTP response) — enforcement not active, counter reset"
  else
    rc=$?
    blocked=$((blocked + 1))
    echo "netpol-guard: canary blocked (curl exit=$rc) consecutive=$blocked/$required"
    if [ "$blocked" -ge "$required" ]; then
      echo "netpol-guard: egress enforcement CONFIRMED ($required consecutive blocked probes)"
      exit 0
    fi
  fi
  sleep "$interval"
done
echo "netpol-guard: FAIL-CLOSED — enforcement not confirmed within ${max_wait}s"
exit 1
`

// AgentReconciler reconciles Agent resources into per-agent Deployments.
type AgentReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Recorder emits Kubernetes events for storage admission decisions
	// (S-139). Optional: unit tests may leave it nil.
	Recorder record.EventRecorder
	// ResourcesConfigMapName / ResourcesConfigMapNamespace (S-287)
	// point at the control-plane-written ConfigMap holding the platform
	// admin's agent pod resource choices (cpu_request, cpu_limit,
	// memory_request, memory_limit). Empty means "no platform override":
	// the operator falls back to its env-var defaults, preserving the
	// pre-S-287 behaviour.
	ResourcesConfigMapName      string
	ResourcesConfigMapNamespace string
	// Browser (S-375) configures per-agent browser pods. Zero value: no
	// browser namespace, nothing browser-related happens.
	Browser BrowserConfig
	// APIReader is an uncached reader for the per-squad browser cap
	// (S-375). Optional: nil falls back to the cached client (tests).
	APIReader client.Reader
	// RuntimeClassName (S-419) is the RuntimeClass every agent pod runs
	// under, e.g. gVisor or Kata, from SKQUAD_AGENT_RUNTIME_CLASS. Empty:
	// the node's default runtime (the field stays unset). Validated at
	// startup by AgentRuntimeClassFromEnv.
	RuntimeClassName string
	// Egress (ADR-0029 D5): agent pods of a squad with egress hosts get the
	// proxy env while the setting is on. Zero value: off.
	Egress AgentEgressConfig
}

// eventf emits a warning event if a Recorder is wired; never fails a
// reconcile because events are best-effort.
func (r *AgentReconciler) eventf(obj runtime.Object, eventType, reason, messageFmt string, args ...interface{}) {
	if r.Recorder != nil {
		r.Recorder.Eventf(obj, eventType, reason, messageFmt, args...)
	}
}

// Reconcile ensures the agent Deployment exists in its squad namespace.
func (r *AgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var agent skquadv1.Agent
	if err := r.Get(ctx, req.NamespacedName, &agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !agent.ObjectMeta.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &agent)
	}
	if controllerutil.AddFinalizer(&agent, agentFinalizer) {
		if err := r.Update(ctx, &agent); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// S-375: the browser step runs before the squad-dependent steps, so a
	// broken squad or a stuck PVC never blocks a revoke's cleanup.
	browser, err := r.reconcileBrowser(ctx, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}

	namespace, squadFound, err := r.findSquadNamespace(ctx, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	// S-377: with no Squad resource and no squad namespace, every create
	// below would fail forever. Report Orphaned instead and wait.
	if !squadFound {
		gone, detail, err := r.squadNamespaceGone(ctx, namespace)
		if err != nil {
			return ctrl.Result{}, err
		}
		if gone {
			return r.markAgentOrphaned(ctx, &agent, namespace, detail, browser)
		}
	}

	// S-135: create-or-adopt the durable workspace PVC before the
	// Deployment so the pod never references a claim that doesn't exist.
	workspace, err := r.reconcileWorkspace(ctx, &agent, namespace)
	if err != nil {
		return ctrl.Result{}, err
	}

	proxyEnv, err := r.agentProxyEnv(ctx, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: deploymentNameFor(&agent), Namespace: namespace},
	}
	replicas := desiredReplicas(&agent, deployment, time.Now)
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, deployment, func() error {
		// Recompute inside the closure: CreateOrUpdate fetches the current
		// Deployment first, and desiredReplicas depends on its current
		// spec.replicas (idle scale-down logic).
		replicas = r.applyAgentDeploymentSpec(ctx, &agent, deployment, proxyEnv)
		return nil
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	// S-104: Ready must derive from observed cluster state (secrets present,
	// mounts applied, pod actually ready) — never from "CR write succeeded".
	ready, reason, message := r.evaluateAgentReadiness(ctx, &agent, deployment, namespace, replicas, workspace)

	return r.updateAgentStatus(ctx, &agent, deployment, agentStatusUpdate{
		Ready:     ready,
		Reason:    reason,
		Message:   message,
		Replicas:  replicas,
		Workspace: workspace,
		Browser:   browser,
	})
}

// reconcileDelete handles an Agent that is being deleted: it cleans up the
// managed resources and removes the finalizer.
func (r *AgentReconciler) reconcileDelete(ctx context.Context, agent *skquadv1.Agent) (ctrl.Result, error) {
	if controllerutil.ContainsFinalizer(agent, agentFinalizer) {
		if err := r.cleanupAgent(ctx, agent); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(agent, agentFinalizer)
		if err := r.Update(ctx, agent); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// applyAgentDeploymentSpec sets the desired Deployment state for the agent
// and returns the desired replica count computed against the Deployment's
// current state.
func (r *AgentReconciler) applyAgentDeploymentSpec(ctx context.Context, agent *skquadv1.Agent, deployment *appsv1.Deployment, proxyEnv []corev1.EnvVar) int32 {
	replicas := desiredReplicas(agent, deployment, time.Now)
	labels := agentLabels(agent)
	ensureAgentLabels(&deployment.Labels, agent)
	deployment.Spec.Replicas = &replicas
	deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: labels}
	deployment.Spec.Template.ObjectMeta.Labels = labels
	deployment.Spec.Template.Spec.ServiceAccountName = agentServiceAccountName
	// The agent runtime never talks to the Kubernetes API; credentials
	// arrive via projected Secret volumes. Keep the (permissionless) SA
	// token out of the pod entirely and harden the container.
	deployment.Spec.Template.Spec.AutomountServiceAccountToken = boolPtr(false)
	// S-135: the workspace PVC is ReadWriteOnce and the agent is a
	// single-replica workload; Recreate guarantees the old pod is fully
	// terminated before a replacement starts, so two pods never race for
	// the RWO volume (RollingUpdate could overlap).
	deployment.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	// S-419: optional sandboxed runtime (gVisor/Kata). Set or cleared on
	// every reconcile, so removing the setting puts agents back on the
	// node's default runtime. Changing it rolls every agent pod.
	applyRuntimeClass(&deployment.Spec.Template.Spec, r.RuntimeClassName)
	container := corev1.Container{
		Name:  agentContainerName,
		Image: agentImage(agent),
		Ports: []corev1.ContainerPort{{
			Name:          "http",
			ContainerPort: runtimeHTTPPort,
			Protocol:      corev1.ProtocolTCP,
		}},
		Env:            append(agentEnv(agent), proxyEnv...),
		LivenessProbe:  httpProbe("/healthz"),
		ReadinessProbe: httpProbe("/readyz"),
		Resources:      r.agentResourceRequirements(ctx, agent),
		SecurityContext: &corev1.SecurityContext{
			RunAsNonRoot:             boolPtr(true),
			AllowPrivilegeEscalation: boolPtr(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
	}
	volumes := agentSecretVolumes(agent)
	mounts := agentSecretVolumeMounts(agent)
	if cfg := workspaceConfig(agent); cfg != nil {
		volumes = append(volumes, corev1.Volume{
			Name: workspaceVolumeName,
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: workspacePVCName(agent),
			}},
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      workspaceVolumeName,
			MountPath: cfg.MountPath,
		})
	}
	if len(volumes) > 0 {
		container.VolumeMounts = mounts
		deployment.Spec.Template.Spec.Volumes = volumes
	} else {
		deployment.Spec.Template.Spec.Volumes = nil
	}
	deployment.Spec.Template.Spec.Containers = []corev1.Container{container}
	// TG-9 slice B: gate the agent workload on confirmed egress
	// enforcement. The init-container must succeed before the agent
	// container starts, closing the netpol startup race (drill finding 1).
	// When the guard is disabled the field is explicitly cleared so
	// CreateOrUpdate removes a previously-installed guard.
	if guard := netpolGuardContainer(); guard != nil {
		deployment.Spec.Template.Spec.InitContainers = []corev1.Container{*guard}
	} else {
		deployment.Spec.Template.Spec.InitContainers = nil
	}
	return replicas
}

// netpolGuardEnabled reports whether the netpol-guard init-container is
// enabled. Default ON (fail-closed posture): only an explicit false/0/no
// disables it.
func netpolGuardEnabled() bool {
	v := strings.ToLower(envOrDefault(envNetpolGuardEnabled, "true"))
	return v != "false" && v != "0" && v != "no"
}

// netpolGuardInt reads a positive integer guard knob, falling back on
// anything unusable (never widens: a bad value can only restore the
// default, not disable or loosen the guard).
func netpolGuardInt(name string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(envOrDefault(name, strconv.Itoa(fallback))))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

// netpolGuardContainer builds the blocking netpol-guard init-container
// for agent pods, or nil when disabled. The container probes the canary
// (a destination ALWAYS blocked from the agent network position) and
// only exits 0 after requiredBlockedProbes consecutive connection-level
// failures confirm that egress policy is enforced.
func netpolGuardContainer() *corev1.Container {
	if !netpolGuardEnabled() {
		return nil
	}
	intervalMS := netpolGuardInt(envNetpolGuardProbeIntervalMS, 250)
	maxWait := netpolGuardInt(envNetpolGuardMaxWaitSeconds, 30)
	required := netpolGuardInt(envNetpolGuardRequiredProbes, 3)
	return &corev1.Container{
		Name:    netpolGuardContainerName,
		Image:   envOrDefault(envNetpolGuardImage, defaultNetpolGuardImage),
		Command: []string{"/bin/sh", "-c", netpolGuardScript},
		Env: []corev1.EnvVar{
			{Name: "NETPOL_GUARD_CANARY_URL", Value: envOrDefault(envNetpolGuardCanaryURL, "https://example.com")},
			// Seconds with millisecond precision so busybox fractional sleep matches probeIntervalMs.
			{Name: "NETPOL_GUARD_PROBE_INTERVAL_SECONDS", Value: fmt.Sprintf("%.3f", float64(intervalMS)/1000.0)},
			{Name: "NETPOL_GUARD_MAX_WAIT_SECONDS", Value: strconv.Itoa(maxWait)},
			{Name: "NETPOL_GUARD_REQUIRED_BLOCKED_PROBES", Value: strconv.Itoa(required)},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10m"),
				corev1.ResourceMemory: resource.MustParse("16Mi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("100m"),
				corev1.ResourceMemory: resource.MustParse("64Mi"),
			},
		},
		SecurityContext: &corev1.SecurityContext{
			RunAsNonRoot: boolPtr(true),
			// curlimages/curl's USER is the non-numeric "curl_user"; kubelet
			// cannot verify non-root from a name, so pin the numeric uid/gid
			// (1000 = curl_user) or the container fails CreateContainerConfigError.
			RunAsUser:                int64Ptr(1000),
			RunAsGroup:               int64Ptr(1000),
			AllowPrivilegeEscalation: boolPtr(false),
			ReadOnlyRootFilesystem:   boolPtr(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
	}
}

// agentEnv builds the container environment for the agent runtime.
func agentEnv(agent *skquadv1.Agent) []corev1.EnvVar {
	env := []corev1.EnvVar{
		{Name: "SKQUAD_AGENT_ID", Value: agent.Spec.AgentID},
		{Name: "SKQUAD_SQUAD_ID", Value: agent.Spec.SquadID},
		{Name: "SKQUAD_AGENT_ROLE", Value: agent.Spec.Role},
		// S-147 (WP6): SKQUAD_AGENT_SYSTEM_PROMPT is no longer injected.
		// The runtime fetches the composed four-tier prompt from the
		// control plane at wake (ADR-0011 D4); spec.systemPrompt remains
		// only as a deprecated passthrough field (one release).
		// WP8 step-4 cutover: SKQUAD_DEFAULT_PROVIDER_ID is gone — the
		// legacy provider-uuid env is no longer injected. SKQUAD_DEFAULT_MODEL
		// now carries ONLY the resolved bound AI Model name (control-plane
		// CR writer); unbound agents get an empty value and the runtime
		// fails loudly instead of serving stale legacy config.
		{Name: "SKQUAD_DEFAULT_MODEL", Value: agent.Spec.DefaultModel},
		// WP5 (ADR-0010): the binding itself, so the runtime and any
		// in-pod tooling can see which AI Model the agent is bound to
		// and which fallback the gateway may serve. SKQUAD_DEFAULT_MODEL
		// above stays populated from the AI Model's model_name (via the
		// control-plane CR writer) so the runtime resolves the bound
		// model without changes.
		{Name: "SKQUAD_AI_MODEL_ID", Value: agent.Spec.AIModelID},
		{Name: "SKQUAD_FALLBACK_MODEL_ID", Value: agent.Spec.FallbackAIModelID},
		{Name: "SKQUAD_IDLE_TIMEOUT", Value: agent.Spec.IdleTimeout},
		// S-178: per-agent reasoning effort (low/medium/high) surfaced in
		// the agent screen composer; the runtime maps it to the LLM
		// request's reasoning_effort parameter.
		{Name: "SKQUAD_THINKING_LEVEL", Value: agent.Spec.ThinkingLevel},
		// S-438: the bound model's accepted reasoning_effort values
		// (comma-joined; empty = model has no thinking knob). The runtime
		// gates reasoning_effort on this set — the Albert incident guard.
		{Name: "SKQUAD_MODEL_THINKING_LEVELS", Value: agent.Spec.ModelThinkingLevels},
		{Name: "SKQUAD_RUNTIME_PORT", Value: fmt.Sprintf("%d", runtimeHTTPPort)},
		{Name: "SKQUAD_CREDENTIALS_DIR", Value: credentialsMount},
		{Name: "SKQUAD_AGENT_CREDENTIAL_PATH", Value: credentialsMount + "/agent"},
	}
	// S-393: name the virtual-key path only when the operator mounts that
	// Secret (agentSecretVolumeMounts). Without the mount the variable
	// would point at nothing, and the security drill FAILs a secret-like
	// path env that is outside every Secret mount. The runtime falls back
	// to the same default path when the variable is absent.
	if agent.Spec.VirtualKeySecret != "" {
		env = append(env, corev1.EnvVar{Name: "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH", Value: virtualKeyMountPath})
	}
	env = append(env, []corev1.EnvVar{
		{Name: "SKQUAD_CONTROL_PLANE_URL", Value: agent.Spec.ControlPlaneURL},
		{Name: "SKQUAD_LLM_GATEWAY_URL", Value: agent.Spec.LLMGatewayURL},
		{Name: "SKQUAD_TASK_LOOP_ENABLED", Value: "true"},
		{Name: "SKQUAD_TASK_POLL_INTERVAL_SECONDS", Value: envOrDefault("SKQUAD_AGENT_TASK_POLL_INTERVAL_SECONDS", "30")},
		{Name: "SKQUAD_INBOX_POLL_INTERVAL_SECONDS", Value: envOrDefault("SKQUAD_AGENT_INBOX_POLL_INTERVAL_SECONDS", "30")},
		{Name: "SKQUAD_INBOX_BATCH_SIZE", Value: envOrDefault("SKQUAD_AGENT_INBOX_BATCH_SIZE", "5")},
		{Name: "SKQUAD_TASK_TIMEOUT_SECONDS", Value: envOrDefault("SKQUAD_AGENT_TASK_TIMEOUT_SECONDS", "900")},
		{Name: "SKQUAD_MAX_LLM_STEPS", Value: envOrDefault("SKQUAD_AGENT_MAX_LLM_STEPS", "8")},
		{Name: "SKQUAD_TASK_SUMMARY_MAX_CHARS", Value: envOrDefault("SKQUAD_AGENT_TASK_SUMMARY_MAX_CHARS", "4000")},
		// S-147 (WP6): SKQUAD_PROMPT_FETCH_ENABLED removed. The composed
		// prompt fetch is now mandatory — there is no legacy env path.
		// S-152/BT-5a (ADR-0012): operator-level kill switch for the
		// built-in platform tools (exec, web_fetch, web_search). Default
		// "true" keeps the runtime default (enabled); set the operator env
		// SKQUAD_AGENT_BUILTIN_TOOLS_ENABLED=false to disable the whole
		// feature fleet-wide regardless of control-plane config. The
		// runtime treats false/0/no as disabled; per-tool enablement and
		// policies still come from the control plane at wake.
		{Name: "SKQUAD_BUILTIN_TOOLS_ENABLED", Value: envOrDefault("SKQUAD_AGENT_BUILTIN_TOOLS_ENABLED", "true")},
		// S-293: run the claimed task's work inside a nested task-subagent,
		// so the agent's main loop pays one reviewed summary per task
		// instead of carrying the whole work transcript. Operator-level
		// switch, default "true" (Ross, 2026-10-25: enabled for all
		// squads). Set SKQUAD_AGENT_TASK_SUBAGENT_ENABLED=false to kill
		// the feature fleet-wide without a redeploy of the runtime. Note
		// the runtime's OWN default is false — an agent pod that does not
		// get this env keeps the legacy in-loop execution path.
		{Name: "SKQUAD_TASK_SUBAGENT_ENABLED", Value: envOrDefault("SKQUAD_AGENT_TASK_SUBAGENT_ENABLED", "true")},
		// S-298: task-subagent turn budget. Per-agent CR value wins; when
		// unset the operator falls back to its own env
		// SKQUAD_AGENT_TASK_SUBAGENT_MAX_TURNS (platform default 128,
		// Ross's setting for the fleet). The runtime's own default stays a
		// last-resort for pods that receive no env at all.
		{Name: "SKQUAD_TASK_SUBAGENT_MAX_TURNS", Value: taskSubagentMaxTurns(agent, envOrDefault("SKQUAD_AGENT_TASK_SUBAGENT_MAX_TURNS", "128"))},
		// S-439: chat tool budget (model steps per chat reply). The
		// per-agent CR value wins; else the operator's platform default.
		{Name: "SKQUAD_CHAT_MAX_TOOL_STEPS", Value: chatMaxToolSteps(agent, envOrDefault("SKQUAD_AGENT_CHAT_MAX_TOOL_STEPS", "8"))},
	}...)
	// S-139 (S-136 follow-up): tell the runtime where the workspace PVC
	// is actually mounted so its auto-resolution matches the real mount
	// even when spec.storage.mountPath is non-default. Only injected when
	// storage is enabled — storage-disabled agents keep the ephemeral
	// /tmp fallback exactly as before.
	if cfg := workspaceConfig(agent); cfg != nil {
		env = append(env, corev1.EnvVar{Name: "SKQUAD_WORKSPACE_MOUNT_PATH", Value: cfg.MountPath})
	}
	// TG-4d (S-264): pass the tool-gateway URL through to agent pods so the
	// runtime can register the synthetic rest_call tool for granted REST
	// resources. Sourced from the operator's own env (chart-injected, see
	// charts/skquad operator-deployment.yaml); when unset the env var is
	// omitted entirely, so the runtime stays fail-closed (no tool).
	if gatewayURL := os.Getenv("SKQUAD_TOOL_GATEWAY_URL"); gatewayURL != "" {
		env = append(env, corev1.EnvVar{Name: "SKQUAD_TOOL_GATEWAY_URL", Value: gatewayURL})
	}
	return append(env, chatStreamingEnv()...)
}

// chatStreamingEnv passes the ADR-0031 chat streaming switch and the list
// of models that keep non-streamed calls to agent pods. Only when set: an
// operator without them (the default, streaming off) leaves the pod spec
// unchanged, so rolling this operator out restarts no agent.
func chatStreamingEnv() []corev1.EnvVar {
	var env []corev1.EnvVar
	if strings.EqualFold(strings.TrimSpace(os.Getenv("SKQUAD_AGENT_CHAT_STREAMING")), "true") {
		env = append(env, corev1.EnvVar{Name: "SKQUAD_CHAT_STREAMING", Value: "true"})
	}
	if models := strings.TrimSpace(os.Getenv("SKQUAD_AGENT_CHAT_STREAMING_DISABLED_MODELS")); models != "" {
		env = append(env, corev1.EnvVar{Name: "SKQUAD_CHAT_STREAMING_DISABLED_MODELS", Value: models})
	}
	return env
}

// updateAgentStatus persists the derived readiness state and chooses the
// next requeue behaviour. When the agent has a durable workspace it also
// surfaces the PVC phase as a WorkspaceReady condition (S-135).
// agentStatusUpdate carries the derived readiness state for
// updateAgentStatus (S-189: params struct replaces the 8-arg signature).
type agentStatusUpdate struct {
	Ready     bool
	Reason    string
	Message   string
	Replicas  int32
	Workspace *workspaceState
	Browser   browserResult
}

func (r *AgentReconciler) updateAgentStatus(ctx context.Context, agent *skquadv1.Agent, deployment *appsv1.Deployment, upd agentStatusUpdate) (ctrl.Result, error) {
	ready, replicas := upd.Ready, upd.Replicas
	setAgentReadyStatus(agent, deployment, upd)
	applyBrowserStatus(agent, upd.Browser)
	if err := r.Status().Update(ctx, agent); err != nil {
		if apierrors.IsConflict(err) {
			// Lost a status race; re-check shortly instead of stalling.
			return ctrl.Result{RequeueAfter: readinessRequeue}, nil
		}
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	}

	if !ready {
		// Keep polling so credential-mount/secret drift and never-ready pods
		// are retried instead of being silently accepted (S-104).
		return ctrl.Result{RequeueAfter: minRequeue(readinessRequeue, upd.Browser.requeue)}, nil
	}
	res := idleRequeue(agent, replicas, time.Now)
	// S-375: keep status.browser fresh (observedAt) and poll a starting
	// browser; also re-check the browser's own idle timer.
	if upd.Browser.status != nil && !res.Requeue {
		res.RequeueAfter = minRequeue(res.RequeueAfter, r.browserRequeue(agent, upd.Browser))
	}
	return res, nil
}

// setAgentReadyStatus writes the readiness fields and the Ready and
// WorkspaceReady conditions from one reconcile pass.
func setAgentReadyStatus(agent *skquadv1.Agent, deployment *appsv1.Deployment, upd agentStatusUpdate) {
	agent.Status.ReadyDeployment = deployment.Name
	agent.Status.WorkloadNamespace = deployment.Namespace
	agent.Status.Replicas = upd.Replicas
	agent.Status.Ready = upd.Ready
	agent.Status.Phase = skquadv1.AgentPhaseProgressing
	if upd.Ready {
		agent.Status.Phase = skquadv1.AgentPhaseReady
	}
	agent.Status.Reason = upd.Reason
	updateIdleSince(agent, time.Now)
	agent.Status.UpdatedAt = metav1.Now()
	setCondition(&agent.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             conditionStatusOf(upd.Ready),
		Reason:             upd.Reason,
		Message:            upd.Message,
		ObservedGeneration: agent.Generation,
	})
	// S-377: the squad is back (or the orphan call was a stale cache).
	removeCondition(&agent.Status.Conditions, conditionOrphaned)
	if ws := upd.Workspace; ws != nil {
		setCondition(&agent.Status.Conditions, metav1.Condition{
			Type:               "WorkspaceReady",
			Status:             conditionStatusOf(ws.bound),
			Reason:             ws.reason,
			Message:            ws.message,
			ObservedGeneration: agent.Generation,
		})
	}
}

// conditionStatusOf maps a boolean to a condition status.
func conditionStatusOf(ok bool) metav1.ConditionStatus {
	if ok {
		return metav1.ConditionTrue
	}
	return metav1.ConditionFalse
}

// browserRequeue is when a ready agent with a browser should be looked at
// again: the browser's own refresh, or sooner when its idle timer runs out
// (an asleep browser has no timer).
func (r *AgentReconciler) browserRequeue(agent *skquadv1.Agent, browser browserResult) time.Duration {
	next := browser.requeue
	since := browserIdleSince(agent)
	if since.IsZero() || browser.status.Phase == skquadv1.BrowserPhaseAsleep {
		return next
	}
	if left := browserIdleLeft(agent, r.Browser, since, time.Now()); left > 0 {
		next = minRequeue(next, left)
	}
	return next
}

// evaluateAgentReadiness derives the agent's Ready condition from real cluster
// state (S-104): the referenced credential/virtual-key Secrets must exist, the
// Deployment template must actually mount them, and the Deployment must report
// ready replicas. A scaled-to-zero agent is Ready by definition (nothing should
// run); anything else is only Ready when observed ready.
func (r *AgentReconciler) evaluateAgentReadiness(ctx context.Context, agent *skquadv1.Agent, deployment *appsv1.Deployment, namespace string, replicas int32, workspace *workspaceState) (bool, string, string) {
	if replicas == 0 {
		return true, "ScaledToZero", fmt.Sprintf("Deployment %s/%s is scaled to zero", namespace, deployment.Name)
	}
	// S-135: an agent with storage enabled must NEVER silently start
	// without its durable workspace — no emptyDir fallback. A Pending,
	// Lost, or misconfigured PVC blocks readiness until resolved.
	if workspace != nil && !workspace.bound {
		return false, "Workspace" + workspace.reason, workspace.message
	}
	if agent.Spec.CredentialSecret == "" {
		// The runtime can never pass /readyz without credentials; say so
		// explicitly instead of blaming the pod (S-104).
		return false, "CredentialNotProvisioned", fmt.Sprintf("agent %s/%s has no credential secret reference; provision its identity", agent.Namespace, agent.Name)
	}
	if agent.Spec.CredentialSecret != "" {
		check := secretMountCheck{
			secretName:    agent.Spec.CredentialSecret,
			volumeName:    volumeAgentCredential,
			label:         "credential",
			missingReason: "CredentialSecretMissing",
			mountReason:   "CredentialMountMissing",
		}
		if ok, reason, msg := r.checkSecretAndMount(ctx, deployment, namespace, check); !ok {
			return false, reason, msg
		}
	}
	if agent.Spec.VirtualKeySecret != "" {
		check := secretMountCheck{
			secretName:    agent.Spec.VirtualKeySecret,
			volumeName:    volumeAgentVirtualKey,
			label:         "virtual-key",
			missingReason: "VirtualKeySecretMissing",
			mountReason:   "VirtualKeyMountMissing",
		}
		if ok, reason, msg := r.checkSecretAndMount(ctx, deployment, namespace, check); !ok {
			return false, reason, msg
		}
	}
	if deployment.Status.ReadyReplicas < replicas {
		return false, "PodNotReady", fmt.Sprintf("deployment %s/%s: %d/%d replicas ready, %d unavailable", namespace, deployment.Name, deployment.Status.ReadyReplicas, replicas, deployment.Status.UnavailableReplicas)
	}
	return true, "DeploymentReady", fmt.Sprintf("Deployment %s/%s is ready", namespace, deployment.Name)
}

type secretMountCheck struct {
	secretName    string
	volumeName    string
	label         string
	missingReason string
	mountReason   string
}

// checkSecretAndMount verifies one credential-class Secret exists and the
// Deployment actually mounts it (volume + container mount). Extracted
// from evaluateAgentReadiness for cognitive complexity (S-126 / S3776).
func (r *AgentReconciler) checkSecretAndMount(ctx context.Context, deployment *appsv1.Deployment, namespace string, check secretMountCheck) (bool, string, string) {
	var secret corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: check.secretName}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return false, check.missingReason, fmt.Sprintf("%s secret %s/%s has not been created yet", check.label, namespace, check.secretName)
		}
		return false, "ReadinessCheckFailed", err.Error()
	}
	if !deploymentHasVolume(deployment, check.volumeName) || !containerHasVolumeMount(deployment, check.volumeName) {
		return false, check.mountReason, fmt.Sprintf("deployment %s/%s does not mount %s secret %s", namespace, deployment.Name, check.label, check.secretName)
	}
	return true, "", ""
}

func deploymentHasVolume(deployment *appsv1.Deployment, name string) bool {
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		if volume.Name == name {
			return true
		}
	}
	return false
}

func containerHasVolumeMount(deployment *appsv1.Deployment, name string) bool {
	for _, container := range deployment.Spec.Template.Spec.Containers {
		for _, mount := range container.VolumeMounts {
			if mount.Name == name {
				return true
			}
		}
	}
	return false
}

func (r *AgentReconciler) cleanupAgent(ctx context.Context, agent *skquadv1.Agent) error {
	// S-375: browser objects first, before the squad lookup, so a broken
	// squad cannot keep an agent's browser pod running.
	if r.Browser.Namespace != "" && agent.Spec.AgentID != "" {
		if err := deleteBrowserObjects(ctx, r.Client, r.Browser.Namespace, browserObjectName(r.Browser, agent.Spec.AgentID)); err != nil {
			return err
		}
	}
	namespace, err := r.squadNamespaceForAgent(ctx, agent)
	if err != nil {
		return err
	}
	// S-135: the workspace PVC follows the agent's lifecycle unless the
	// retain annotation opts out. Cross-namespace ownerReferences are
	// invalid (Agent CR lives in the operator namespace, the PVC in the
	// squad namespace), so the finalizer — same pattern as the
	// Deployment — is the GC mechanism.
	if !retainPVCRequested(agent) {
		if err := deleteIfExists(ctx, r.Client, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: workspacePVCName(agent), Namespace: namespace},
		}); err != nil {
			return err
		}
	}
	return deleteIfExists(ctx, r.Client, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: deploymentNameFor(agent), Namespace: namespace},
	})
}

// deploymentNameFor returns the S-156 deterministic Deployment name
// (skquad-<owner>-agent-<agent>) when the control plane supplied one, and
// the CR name otherwise (agents created before S-156).
func deploymentNameFor(agent *skquadv1.Agent) string {
	if name := strings.TrimSpace(agent.Spec.DeploymentName); name != "" {
		return name
	}
	return agent.Name
}

// retainPVCRequested reports whether the Agent opts to keep its workspace
// PVC after deletion (skquad.io/retain-pvc: "true").
func retainPVCRequested(agent *skquadv1.Agent) bool {
	return agent.GetAnnotations()[RetainPVCKeepAnnotation] == "true"
}

// workspaceState is the reconciled view of the per-agent workspace PVC
// (S-135). nil means the agent has no durable workspace configured.
type workspaceState struct {
	bound   bool
	reason  string // Bound | Pending | Lost | InvalidStorageSize
	message string
}

// workspaceConfig returns the effective storage configuration with
// defaults applied, or nil when the agent has no durable workspace.
// PORTABILITY RULE (S-135): StorageClass is passed through untouched —
// empty means "cluster default" and the PVC omits storageClassName.
func workspaceConfig(agent *skquadv1.Agent) *skquadv1.AgentStorage {
	if agent.Spec.Storage == nil || !agent.Spec.Storage.Enabled {
		return nil
	}
	cfg := *agent.Spec.Storage
	if cfg.Size == "" {
		cfg.Size = defaultWorkspaceSize
	}
	if cfg.MountPath == "" {
		cfg.MountPath = defaultWorkspaceMountPath
	}
	return &cfg
}

// workspacePVCName returns the name of the agent's durable workspace PVC.
// S-261: the control plane fixes a friendly name
// (<owner>-<squad>-<agent>-workspace-<guid>) in spec.workspacePVCName at
// agent creation; the operator uses it verbatim everywhere the claim is
// referenced (pod volume, create, delete) so the name can never drift.
// CRs written before S-261 leave the field empty and keep the legacy
// agent-<cr-name>-workspace derivation — existing volumes are never
// renamed.
func workspacePVCName(agent *skquadv1.Agent) string {
	if name := strings.TrimSpace(agent.Spec.WorkspacePVCName); name != "" {
		return name
	}
	return fmt.Sprintf("agent-%s-workspace", agent.Name)
}

// reconcileWorkspace ensures the per-agent workspace PVC exists and maps
// its phase into a WorkspaceReady state. Returns nil when the agent has
// no durable workspace. A bad size is reported via the state (not a
// reconcile error) so the condition surfaces on the CR.
func (r *AgentReconciler) reconcileWorkspace(ctx context.Context, agent *skquadv1.Agent, namespace string) (*workspaceState, error) {
	cfg := workspaceConfig(agent)
	if cfg == nil {
		return nil, nil
	}
	state := &workspaceState{}
	requested, err := resource.ParseQuantity(cfg.Size)
	if err != nil {
		state.reason = "InvalidStorageSize"
		state.message = fmt.Sprintf("agent %s/%s storage.size %q is not a valid Kubernetes quantity: %v", agent.Namespace, agent.Name, cfg.Size, err)
		return state, nil
	}
	// S-139 admission: never create a PVC above the platform cap, even
	// when the CR was applied directly (bypassing API validation). The
	// agent stays not-ready with an explicit reason and a warning event.
	max := maxAgentStorage()
	if requested.Cmp(max) > 0 {
		state.reason = "StorageSizeExceedsPlatformMax"
		state.message = fmt.Sprintf("agent %s/%s requests %s, above the platform max %s (%s); PVC not created", agent.Namespace, agent.Name, cfg.Size, max.String(), envMaxAgentStorage)
		r.eventf(agent, corev1.EventTypeWarning, "StorageSizeExceedsPlatformMax", "%s", state.message)
		return state, nil
	}
	pvc, err := r.ensureWorkspacePVC(ctx, agent, namespace, cfg)
	if err != nil {
		return nil, err
	}
	switch pvc.Status.Phase {
	case corev1.ClaimBound:
		state.bound = true
		state.reason = "Bound"
		state.message = fmt.Sprintf("workspace PVC %s/%s is bound", namespace, pvc.Name)
	case corev1.ClaimLost:
		state.reason = "Lost"
		state.message = fmt.Sprintf("workspace PVC %s/%s is lost; storage is unavailable", namespace, pvc.Name)
	default:
		state.reason = "Pending"
		state.message = fmt.Sprintf("workspace PVC %s/%s is %s; agent will not start without durable storage", namespace, pvc.Name, pvc.Status.Phase)
	}
	return state, nil
}

// ensureWorkspacePVC create-or-adopts the per-agent workspace PVC in
// the squad namespace. PVC fields (storageClassName, accessModes,
// resources) are immutable once bound, so an existing claim is adopted
// as-is — the operator never fights the cluster over a live volume.
func (r *AgentReconciler) ensureWorkspacePVC(ctx context.Context, agent *skquadv1.Agent, namespace string, cfg *skquadv1.AgentStorage) (*corev1.PersistentVolumeClaim, error) {
	name := workspacePVCName(agent)
	var pvc corev1.PersistentVolumeClaim
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &pvc)
	if err == nil {
		// Adopt as-is, but migrate the workspace-PVC marker label onto
		// claims created before S-139 so the orphan GC can see them.
		if err := r.migrateWorkspacePVCMarker(ctx, &pvc); err != nil {
			return nil, err
		}
		return &pvc, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, err
	}
	return r.createWorkspacePVC(ctx, agent, namespace, cfg)
}

// migrateWorkspacePVCMarker adds the workspace-PVC marker label onto
// claims created before S-139 so the orphan GC can see them.
func (r *AgentReconciler) migrateWorkspacePVCMarker(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	if pvc.Labels[LabelWorkspacePVC] == "true" {
		return nil
	}
	patched := pvc.DeepCopy()
	if patched.Labels == nil {
		patched.Labels = map[string]string{}
	}
	patched.Labels[LabelWorkspacePVC] = "true"
	if err := r.Update(ctx, patched); err != nil && !apierrors.IsConflict(err) {
		return err
	}
	return nil
}

// createWorkspacePVC creates a fresh workspace PVC; losing a create race
// with another reconcile adopts the winner.
func (r *AgentReconciler) createWorkspacePVC(ctx context.Context, agent *skquadv1.Agent, namespace string, cfg *skquadv1.AgentStorage) (*corev1.PersistentVolumeClaim, error) {
	pvc := corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      workspacePVCName(agent),
			Namespace: namespace,
			Labels: func() map[string]string {
				labels := agentLabels(agent)
				labels[LabelWorkspacePVC] = "true"
				return labels
			}(),
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(cfg.Size),
				},
			},
		},
	}
	// PORTABILITY RULE (S-135): storageClassName is set ONLY when the
	// CR explicitly names a StorageClass. Empty means the cluster
	// default — the field is omitted entirely so this works on any
	// Kubernetes flavour (OpenShift/EKS/GKE/...). No provisioner name
	// is ever hardcoded in the operator.
	if cfg.StorageClass != "" {
		storageClass := cfg.StorageClass
		pvc.Spec.StorageClassName = &storageClass
	}
	if err := r.Create(ctx, &pvc); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Lost a create race with another reconcile; adopt the winner.
			if getErr := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: pvc.Name}, &pvc); getErr != nil {
				return nil, getErr
			}
			return &pvc, nil
		}
		return nil, err
	}
	workspacePVCCreatedTotal.Inc()
	return &pvc, nil
}

func envOrDefault(name string, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// taskSubagentMaxTurns resolves the S-298 turn budget for one agent pod:
// the per-agent CR value (spec.taskSubagentMaxTurns) wins when >0;
// otherwise the supplied platform default (the operator's own
// SKQUAD_AGENT_TASK_SUBAGENT_MAX_TURNS, default "128") is used. A
// non-positive CR value is treated as "unset" so a stray 0 can never
// starve the runtime of its budget.
func taskSubagentMaxTurns(agent *skquadv1.Agent, platformDefault string) string {
	if agent != nil && agent.Spec.TaskSubagentMaxTurns > 0 {
		return strconv.Itoa(agent.Spec.TaskSubagentMaxTurns)
	}
	return platformDefault
}

// chatMaxToolSteps resolves the S-439 chat tool budget for one agent
// pod: the per-agent CR value (spec.chatMaxToolSteps) wins when >0;
// otherwise the supplied platform default (the operator's own
// SKQUAD_AGENT_CHAT_MAX_TOOL_STEPS, default "8").
func chatMaxToolSteps(agent *skquadv1.Agent, platformDefault string) string {
	if agent != nil && agent.Spec.ChatMaxToolSteps > 0 {
		return strconv.Itoa(agent.Spec.ChatMaxToolSteps)
	}
	return platformDefault
}

// maxAgentStorage parses the platform per-agent storage cap from
// SKQUAD_MAX_AGENT_STORAGE; invalid or unset falls back to 10Gi (the
// same default the control-plane API enforces, S-139).
func maxAgentStorage() resource.Quantity {
	if q, err := resource.ParseQuantity(envOrDefault(envMaxAgentStorage, defaultMaxAgentStorage)); err == nil {
		return q
	}
	return resource.MustParse(defaultMaxAgentStorage)
}

// agentResourceRequirements gives the agent container explicit cpu/memory
// requests+limits. Tenant namespaces carry a ResourceQuota that requires
// every container to declare them (S-85); without this the ReplicaSet is
// rejected at admission and the agent can never wake.
//
// Resolution order per value (S-287): the platform override ConfigMap
// written by the control-plane (Settings → Platform page) wins; then the
// operator's env-var override; then the built-in default. A missing,
// unreadable, or invalid ConfigMap value is never fatal — it falls back
// down the chain so agent scheduling cannot be wedged by a bad override.
func (r *AgentReconciler) agentResourceRequirements(ctx context.Context, agent *skquadv1.Agent) corev1.ResourceRequirements {
	override := r.agentResourcesOverride(ctx)
	// GP-0 precedence: ConfigMap override (live ops knob, S-287) →
	// per-flavor tier on the CR (control-plane resolved) → operator env →
	// built-in default. Unparseable values fall through, never fatal.
	crCPUReq, crMemReq, crCPULim, crMemLim := "", "", "", ""
	if agent != nil {
		crCPUReq, crMemReq = agent.Spec.ResourceCPURequest, agent.Spec.ResourceMemoryRequest
		crCPULim, crMemLim = agent.Spec.ResourceCPULimit, agent.Spec.ResourceMemoryLimit
	}
	pick := func(cmKey, crVal, envKey, fallback string) resource.Quantity {
		if v, ok := override[cmKey]; ok {
			if q, err := resource.ParseQuantity(v); err == nil && !q.IsZero() {
				return q
			}
		}
		if crVal != "" {
			if q, err := resource.ParseQuantity(crVal); err == nil && !q.IsZero() {
				return q
			}
		}
		if q, err := resource.ParseQuantity(envOrDefault(envKey, fallback)); err == nil {
			return q
		}
		return resource.MustParse(fallback)
	}
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    pick("cpu_request", crCPUReq, "SKQUAD_AGENT_CPU_REQUEST", "100m"),
			corev1.ResourceMemory: pick("memory_request", crMemReq, "SKQUAD_AGENT_MEMORY_REQUEST", "128Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    pick("cpu_limit", crCPULim, "SKQUAD_AGENT_CPU_LIMIT", "500m"),
			corev1.ResourceMemory: pick("memory_limit", crMemLim, "SKQUAD_AGENT_MEMORY_LIMIT", "512Mi"),
		},
	}
}

// agentResourcesOverride reads the platform override ConfigMap.
// Missing/unreadable ConfigMaps yield an empty map (non-fatal by
// design — same posture as the embedder runtime override, ADR-0013).
func (r *AgentReconciler) agentResourcesOverride(ctx context.Context) map[string]string {
	if r.ResourcesConfigMapName == "" || r.ResourcesConfigMapNamespace == "" {
		return nil
	}
	cm := &corev1.ConfigMap{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: r.ResourcesConfigMapNamespace, Name: r.ResourcesConfigMapName}, cm); err != nil {
		return nil
	}
	return cm.Data
}

// SetupWithManager registers the Agent controller with a controller-runtime
// manager.
func (r *AgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// The agent Deployment lives in the squad namespace while the Agent CR
	// lives in the operator namespace, so an ownerRef-based Owns() is not
	// valid cross-namespace. Watch Deployments and map them back to their
	// Agent via the skquad.io/agent-id label — this is the self-healing
	// path for agents whose pods regress or never become ready (S-104).
	return ctrl.NewControllerManagedBy(mgr).
		For(&skquadv1.Agent{}).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(r.mapAgentLabeledResource)).
		Watches(&corev1.PersistentVolumeClaim{}, handler.EnqueueRequestsFromMapFunc(r.mapAgentLabeledResource)).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.mapAgentResourcesConfigMap)).
		// S-377: a Squad resource that appears wakes its orphaned agents.
		// ADR-0029: with agent egress on, a Squad change wakes all its
		// agents, so a host list that empties or fills reaches their env.
		Watches(&skquadv1.Squad{}, handler.EnqueueRequestsFromMapFunc(r.mapSquadToAgents)).
		Complete(r)
}

// mapAgentResourcesConfigMap (S-287) enqueues every Agent when the
// platform agent-resources override ConfigMap changes, so a Settings →
// Platform edit converges all running agent Deployments without a
// redeploy. Only the well-known ConfigMap name triggers; anything else
// is ignored.
func (r *AgentReconciler) mapAgentResourcesConfigMap(ctx context.Context, obj client.Object) []reconcile.Request {
	if r.ResourcesConfigMapName == "" || obj.GetName() != r.ResourcesConfigMapName {
		return nil
	}
	var agents skquadv1.AgentList
	if err := r.List(ctx, &agents); err != nil {
		return nil
	}
	requests := make([]reconcile.Request, 0, len(agents.Items))
	for i := range agents.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&agents.Items[i])})
	}
	return requests
}

// mapAgentLabeledResource maps a Deployment or workspace PVC change back
// to the owning Agent CR by the skquad.io/agent-id label the control
// plane sets on the Agent and the operator sets on owned resources.
func (r *AgentReconciler) mapAgentLabeledResource(ctx context.Context, obj client.Object) []reconcile.Request {
	agentID := obj.GetLabels()[LabelAgentID]
	if agentID == "" {
		return nil
	}
	var agents skquadv1.AgentList
	if err := r.List(ctx, &agents, client.MatchingLabels{LabelAgentID: agentID}); err != nil {
		return nil
	}
	requests := make([]reconcile.Request, 0, len(agents.Items))
	for i := range agents.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&agents.Items[i])})
	}
	return requests
}

// agentProxyEnv (ADR-0029 D5) returns the proxy env when the setting is
// on and the agent's squad has egress hosts, else nil.
func (r *AgentReconciler) agentProxyEnv(ctx context.Context, agent *skquadv1.Agent) ([]corev1.EnvVar, error) {
	if !r.Egress.Enabled() {
		return nil, nil
	}
	var squads skquadv1.SquadList
	if err := r.List(ctx, &squads, client.InNamespace(agent.Namespace)); err != nil {
		return nil, err
	}
	for i := range squads.Items {
		if squads.Items[i].Spec.SquadID == agent.Spec.SquadID && r.Egress.squadUsesProxy(&squads.Items[i]) {
			return r.Egress.agentProxyEnv(agent), nil
		}
	}
	return nil, nil
}

func (r *AgentReconciler) squadNamespaceForAgent(ctx context.Context, agent *skquadv1.Agent) (string, error) {
	namespace, _, err := r.findSquadNamespace(ctx, agent)
	return namespace, err
}

// findSquadNamespace returns the agent's squad namespace and whether a
// Squad resource with the agent's squadId exists. Without one it falls
// back to squad-<squadId> (agents older than Squad resources).
func (r *AgentReconciler) findSquadNamespace(ctx context.Context, agent *skquadv1.Agent) (string, bool, error) {
	var squads skquadv1.SquadList
	if err := r.List(ctx, &squads, client.InNamespace(agent.Namespace)); err != nil {
		return "", false, err
	}
	for i := range squads.Items {
		if squads.Items[i].Spec.SquadID == agent.Spec.SquadID {
			return SquadNamespace(&squads.Items[i]), true, nil
		}
	}
	if agent.Spec.SquadID == "" {
		return "", false, fmt.Errorf("agent %s/%s has empty squadId", agent.Namespace, agent.Name)
	}
	return "squad-" + agent.Spec.SquadID, false, nil
}

// agentPodNameLabel and agentPodName mark a pod as an agent pod. The
// squad network policies select agent pods by this label (ADR-0030 D2,
// D3), so it is set only here, and browser pods never carry it.
const (
	agentPodNameLabel = "app.kubernetes.io/name"
	agentPodName      = "skquad-agent"
)

// agentPodSelector selects the agent pods in a squad namespace.
func agentPodSelector() metav1.LabelSelector {
	return metav1.LabelSelector{MatchLabels: map[string]string{agentPodNameLabel: agentPodName}}
}

func agentLabels(agent *skquadv1.Agent) map[string]string {
	return map[string]string{
		"app.kubernetes.io/managed-by": managedBy,
		agentPodNameLabel:              agentPodName,
		LabelAgentID:                   agent.Spec.AgentID,
		"skquad.io/squad-id":           agent.Spec.SquadID,
	}
}

func ensureAgentLabels(labels *map[string]string, agent *skquadv1.Agent) {
	if *labels == nil {
		*labels = map[string]string{}
	}
	for key, value := range agentLabels(agent) {
		(*labels)[key] = value
	}
}

func agentImage(agent *skquadv1.Agent) string {
	if agent.Spec.Image == "" {
		return defaultAgentImage
	}
	return agent.Spec.Image
}

func desiredReplicas(agent *skquadv1.Agent, deployment *appsv1.Deployment, now func() time.Time) int32 {
	if agent.Spec.DesiredActive {
		return 1
	}
	// WS-LEASE: an active workspace browse lease keeps the pod up even
	// though the agent is not busy — a human is looking at its files.
	if workspaceLeaseActive(agent, now()) {
		return 1
	}
	current := int32(0)
	if deployment.Spec.Replicas != nil {
		current = *deployment.Spec.Replicas
	}
	if current == 0 {
		return 0
	}
	timeout := idleTimeout(agent)
	if timeout <= 0 {
		return 0
	}
	if agent.Status.IdleSince.IsZero() {
		return 1
	}
	if now().Sub(agent.Status.IdleSince.Time) < timeout {
		return 1
	}
	return 0
}

func updateIdleSince(agent *skquadv1.Agent, now func() time.Time) {
	if agent.Spec.DesiredActive || workspaceLeaseActive(agent, now().UTC()) {
		agent.Status.IdleSince = metav1.Time{}
		return
	}
	if agent.Status.IdleSince.IsZero() {
		agent.Status.IdleSince = metav1.NewTime(now().UTC())
	}
}

// workspaceLeaseAnnotation is stamped by the control-plane on every
// workspace API request (wake-on-browse + keep-awake, WS-LEASE). The
// control-plane's CR upsert is a server-side apply that never claims this
// annotation, so it survives spec rewrites; the CP refreshes it with a
// plain merge-patch under its own field ownership.
const workspaceLeaseAnnotation = "skquad.io/workspace-lease-until"

func workspaceLeaseUntil(agent *skquadv1.Agent) (time.Time, bool) {
	raw, ok := agent.Annotations[workspaceLeaseAnnotation]
	if !ok {
		return time.Time{}, false
	}
	until, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return until, true
}

func workspaceLeaseActive(agent *skquadv1.Agent, now time.Time) bool {
	until, ok := workspaceLeaseUntil(agent)
	return ok && until.After(now)
}

func idleRequeue(agent *skquadv1.Agent, replicas int32, now func() time.Time) ctrl.Result {
	if agent.Spec.DesiredActive || replicas == 0 || agent.Status.IdleSince.IsZero() {
		// WS-LEASE: a lease that will lapse needs a re-evaluation tick at
		// expiry even while the idle timer itself is not armed.
		if !agent.Spec.DesiredActive && replicas > 0 {
			if until, ok := workspaceLeaseUntil(agent); ok && until.After(now()) {
				return ctrl.Result{RequeueAfter: until.Sub(now())}
			}
		}
		return ctrl.Result{}
	}
	timeout := idleTimeout(agent)
	if timeout <= 0 {
		return ctrl.Result{}
	}
	remaining := timeout - now().Sub(agent.Status.IdleSince.Time)
	if remaining <= 0 {
		return ctrl.Result{Requeue: true}
	}
	return ctrl.Result{RequeueAfter: remaining}
}

func idleTimeout(agent *skquadv1.Agent) time.Duration {
	if agent.Spec.IdleTimeout == "" {
		return 0
	}
	timeout, err := time.ParseDuration(agent.Spec.IdleTimeout)
	if err != nil {
		return 0
	}
	return timeout
}

func httpProbe(path string) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: path,
				Port: intstr.FromString("http"),
			},
		},
	}
}

func agentSecretVolumes(agent *skquadv1.Agent) []corev1.Volume {
	var volumes []corev1.Volume
	if agent.Spec.CredentialSecret != "" {
		volumes = append(volumes, corev1.Volume{
			Name: volumeAgentCredential,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: agent.Spec.CredentialSecret,
			}},
		})
	}
	if agent.Spec.VirtualKeySecret != "" {
		volumes = append(volumes, corev1.Volume{
			Name: volumeAgentVirtualKey,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: agent.Spec.VirtualKeySecret,
			}},
		})
	}
	for i, ws := range agent.Spec.WorkspaceSecrets {
		if ws.SecretName == "" || ws.ResourceID == "" {
			continue
		}
		volumes = append(volumes, corev1.Volume{
			Name: fmt.Sprintf("workspace-%d", i),
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: ws.SecretName,
			}},
		})
	}
	return volumes
}

func agentSecretVolumeMounts(agent *skquadv1.Agent) []corev1.VolumeMount {
	var mounts []corev1.VolumeMount
	if agent.Spec.CredentialSecret != "" {
		mounts = append(mounts, corev1.VolumeMount{
			Name:      volumeAgentCredential,
			MountPath: credentialsMount + "/agent",
			ReadOnly:  true,
		})
	}
	if agent.Spec.VirtualKeySecret != "" {
		mounts = append(mounts, corev1.VolumeMount{
			Name:      volumeAgentVirtualKey,
			MountPath: virtualKeyMountPath,
			ReadOnly:  true,
		})
	}
	for i, ws := range agent.Spec.WorkspaceSecrets {
		if ws.SecretName == "" || ws.ResourceID == "" {
			continue
		}
		mounts = append(mounts, corev1.VolumeMount{
			Name:      fmt.Sprintf("workspace-%d", i),
			MountPath: fmt.Sprintf("%s/%s", workspacesMount, ws.ResourceID),
			ReadOnly:  true,
		})
	}
	return mounts
}
