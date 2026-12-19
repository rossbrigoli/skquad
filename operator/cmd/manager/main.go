// Package main is the entrypoint for the skquad operator.
//
// It reconciles the Squad and Agent custom resources: squad namespaces + base
// resources, agent Deployments (scale-to-zero), secrets, and network policies.
// See docs/deployment-operator.md.
package main

import (
	"context"
	"flag"
	"os"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	skquadv1 "github.com/skquad-ai/skquad/operator/internal/api/v1"
	"github.com/skquad-ai/skquad/operator/internal/controller"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(skquadv1.AddToScheme(scheme))
}

// leaderElectionID identifies this operator in the leader election lease. It is
// a contract: a second manager using a different id would not contend for the
// same lease, and both would reconcile the same custom resources.
const leaderElectionID = "skquad-operator.skquad.io"

// config holds the manager settings that come from the command line.
type config struct {
	metricsAddr    string
	probeAddr      string
	leaderElection bool
}

// registerFlags binds the manager's flags to a given flag set. Production uses
// the process flag set; tests pass an isolated one so registration can be
// asserted without polluting global state.
func registerFlags(fs *flag.FlagSet, cfg *config, zapOpts *zap.Options) {
	fs.StringVar(&cfg.metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	fs.StringVar(&cfg.probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	fs.BoolVar(&cfg.leaderElection, "leader-elect", false, "Enable leader election for controller manager.")
	zapOpts.BindFlags(fs)
}

// managerOptions translates parsed configuration into controller-runtime manager
// options.
func managerOptions(cfg config) ctrl.Options {
	return ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress: cfg.metricsAddr,
		},
		HealthProbeBindAddress: cfg.probeAddr,
		LeaderElection:         cfg.leaderElection,
		LeaderElectionID:       leaderElectionID,
		// These resources are only ever touched by fixed, known names, which
		// RBAC scopes via resourceNames. resourceNames does not apply to
		// list/watch, so caching them would demand cluster-wide list
		// permissions; the manager client reads them directly instead.
		//
		// Secrets MUST stay in this list: RBAC withholds list/watch on
		// secrets by design (ADR-0009), so a cached Secret read spins up a
		// cluster-scoped informer that can never sync and blocks the
		// reconcile worker forever (incident 2026-09-24: agent-139e6315
		// never received its credential mounts because the first
		// evaluateAgentReadiness Secret Get hung the single agent-controller
		// worker). Keep this in sync with the resourceNames-scoped types in
		// charts/skquad/templates/operator-rbac.yaml.
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{
					&corev1.Secret{},
					&corev1.ServiceAccount{},
					&rbacv1.Role{},
					&rbacv1.RoleBinding{},
					// S-415: get on one ClusterRole by name only.
					&rbacv1.ClusterRole{},
					&networkingv1.NetworkPolicy{},
					&corev1.ResourceQuota{},
					// ADR-0013: the embedder runtime override ConfigMap is
					// read by fixed name each reconcile; a cached read would
					// demand cluster-wide configmaps list/watch (forbidden by
					// design — same posture as Secrets above).
					&corev1.ConfigMap{},
					// S-375: per-agent browser Services and Pods are read in
					// the browser namespace only, where a namespaced Role
					// grants get/list. A cached read would start a
					// cluster-wide informer that can never sync and hang the
					// single Agent worker (the 2026-09-24 incident again).
					&corev1.Service{},
					&corev1.Pod{},
				},
			},
		},
		// S-287: the Agent controller watches the agent-resources override
		// ConfigMap so a Settings → Platform edit converges every agent
		// Deployment without a redeploy. list/watch cannot be name-scoped,
		// so the informer is confined to the operator's own namespace —
		// matching the namespaced Role in charts/skquad/templates/
		// operator-rbac.yaml. Client reads stay direct (DisableFor above).
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&corev1.ConfigMap{}: {
					Namespaces: map[string]cache.Config{
						envOrDefault("SKQUAD_NAMESPACE", "skquad"): {},
					},
				},
			},
		},
	}
}

// logBrowserConfig reports the S-375 browser config outcome: a bad or
// missing config disables per-agent create (fail closed) but keeps
// cleanup and the operator up; an enabled config logs its proxy mode.
// Extracted from main for cognitive complexity (S3776).
func logBrowserConfig(cfg controller.BrowserConfig, err error) controller.BrowserConfig {
	if err != nil {
		ctrl.Log.Error(err, "per-agent browser pods unavailable", "namespace", cfg.Namespace)
		return cfg
	}
	if cfg.Enabled {
		ctrl.Log.Info("per-agent browser pods enabled", "namespace", cfg.Namespace, "proxy", cfg.SharedProxyURL)
	}
	return cfg
}

// logAgentEgressConfig reports the agent egress setting (ADR-0029 D5);
// an invalid one is logged and left off.
func logAgentEgressConfig(cfg controller.AgentEgressConfig, err error) controller.AgentEgressConfig {
	if err != nil {
		ctrl.Log.Error(err, "agent egress through the proxy is off: invalid setting")
		return cfg
	}
	if cfg.Enabled() {
		ctrl.Log.Info("agent egress through the proxy is on for squads with hosts", "proxy", cfg.ProxyURL, "namespace", cfg.Namespace)
	}
	return cfg
}

func main() {
	cfg := &config{}
	opts := zap.Options{Development: true}
	registerFlags(flag.CommandLine, cfg, &opts)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// S-419: optional sandboxed RuntimeClass for agent pods. An invalid
	// name stops the operator: running agents outside the sandbox the
	// admin asked for is worse than not reconciling at all.
	agentReconciler, err := agentReconcilerFromEnv(os.Getenv)
	if err != nil {
		ctrl.Log.Error(err, "invalid agent RuntimeClass setting")
		os.Exit(1)
	}
	if agentReconciler.RuntimeClassName != "" {
		ctrl.Log.Info("agent pods run under a RuntimeClass", "runtimeClassName", agentReconciler.RuntimeClassName)
	}

	managerOpts := managerOptions(*cfg)
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), managerOpts)
	if err != nil {
		ctrl.Log.Error(err, "unable to start manager")
		os.Exit(1)
	}

	// ADR-0029 D5: agent egress through the shared proxy. An invalid
	// setting turns it off (no agent is pointed at a proxy it cannot
	// reach) and keeps the operator up.
	egressCfg := logAgentEgressConfig(controller.AgentEgressConfigFromEnv(os.Getenv))
	agentReconciler.Egress = egressCfg
	// S-375: per-agent browser pods. A bad or missing config disables
	// per-agent create (fail closed) but keeps cleanup and the operator up.
	// Logging extracted to logBrowserConfig for S3776. The squad
	// reconciler reads it too (ADR-0030: browsers in squad namespaces).
	browserCfg := logBrowserConfig(controller.BrowserConfigFromEnv(os.Getenv))
	if err := (&controller.SquadReconciler{
		Client:                      mgr.GetClient(),
		Scheme:                      mgr.GetScheme(),
		APIServerServiceAccountName: envOrDefault(envAPIServerServiceAccount, "skquad-api-server"),
		Egress:                      egressCfg,
		Browser:                     browserCfg,
		OperatorServiceAccountName:  envOrDefault(envOperatorServiceAccount, "skquad-operator"),
	}).SetupWithManager(mgr); err != nil {
		ctrl.Log.Error(err, "unable to create Squad controller")
		os.Exit(1)
	}
	agentReconciler.Browser = browserCfg
	agentReconciler.APIReader = mgr.GetAPIReader()
	agentReconciler.Client = mgr.GetClient()
	agentReconciler.Scheme = mgr.GetScheme()
	agentReconciler.Recorder = mgr.GetEventRecorderFor("skquad-agent-controller")
	// S-287: platform-configurable agent pod resources. The control-plane
	// writes the admin's Settings → Platform choices into this ConfigMap;
	// the operator reads it on every reconcile and watches it so edits
	// converge running agents immediately.
	agentReconciler.ResourcesConfigMapName = envOrDefault("SKQUAD_AGENT_RESOURCES_CONFIGMAP", "skquad-agent-resources")
	agentReconciler.ResourcesConfigMapNamespace = envOrDefault("SKQUAD_NAMESPACE", "skquad")
	if err := agentReconciler.SetupWithManager(mgr); err != nil {
		ctrl.Log.Error(err, "unable to create Agent controller")
		os.Exit(1)
	}

	// S-139: orphaned workspace PVC GC. Runs once at startup and then on
	// a fixed interval inside the manager (leader-elected: only the leader
	// sweeps). Scoped by construction — labeled workspace PVCs inside
	// squad namespaces only (see internal/controller/workspace_gc.go).
	if err := mgr.Add(orphanPVCGCRunnable(mgr)); err != nil {
		ctrl.Log.Error(err, "unable to add orphan workspace PVC GC runnable")
		os.Exit(1)
	}
	// S-375: orphaned per-agent browser objects (leader-elected).
	if browserCfg.Namespace != "" {
		if err := mgr.Add(orphanBrowserGCRunnable(mgr, browserCfg)); err != nil {
			ctrl.Log.Error(err, "unable to add orphan browser GC runnable")
			os.Exit(1)
		}
	}

	// S-212: GPU-aware embedder reconciliation. Polls cluster Nodes and
	// patches the skquad-embedder Deployment between GPU and CPU shapes
	// per the configured mode (auto|gpu|cpu). Leader-elected via the
	// manager; idempotent per pass.
	embedderReconciler := &controller.EmbedderGPUReconciler{
		Client: mgr.GetClient(),
		Cfg: controller.EmbedderGPUConfig{
			Namespace:        envOrDefault("SKQUAD_EMBEDDER_NAMESPACE", envOrDefault("SKQUAD_NAMESPACE", "skquad")),
			DeploymentName:   envOrDefault("SKQUAD_EMBEDDER_DEPLOYMENT", "skquad-embedder"),
			Mode:             envOrDefault("SKQUAD_EMBEDDER_GPU_MODE", "auto"),
			GPUNodeLabelKey:  envOrDefault("SKQUAD_GPU_NODE_LABEL_KEY", ""),
			GPUResourceNames: controller.ParseGPUResourceNames(envOrDefault("SKQUAD_GPU_RESOURCE_NAMES", controller.DefaultGPUResourceNames)),
			// ADR-0013: runtime selection. The control-plane writes the
			// platform-admin's choice into this ConfigMap; the operator
			// reads it and selects the image variant + pod shape. Image
			// refs per runtime come from the chart via env.
			RuntimeConfigMapName: envOrDefault("SKQUAD_EMBEDDER_RUNTIME_CONFIGMAP", "skquad-embedder-config"),
			RuntimeConfigMapKey:  envOrDefault("SKQUAD_EMBEDDER_RUNTIME_KEY", "runtime"),
			ImageByRuntime:       embedderImagesFromEnv(),
			CUDARuntimeClass:     envOrDefault("SKQUAD_EMBEDDER_CUDA_RUNTIME_CLASS", "nvidia"),
		},
	}
	if err := mgr.Add(embedderReconciler); err != nil {
		ctrl.Log.Error(err, "unable to add embedder GPU reconciler")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	ctrl.Log.Info("starting skquad operator")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		ctrl.Log.Error(err, "manager exited")
		os.Exit(1)
	}
}

// envAPIServerServiceAccount overrides the ServiceAccount the Squad reconciler
// grants to the API server inside squad namespaces.
const envAPIServerServiceAccount = "SKQUAD_API_SERVER_SERVICE_ACCOUNT_NAME"

// envOperatorServiceAccount names the operator's own ServiceAccount, which
// the Squad reconciler binds to the browser ClusterRole in squad
// namespaces when browsers run there (ADR-0030).
const envOperatorServiceAccount = "SKQUAD_OPERATOR_SERVICE_ACCOUNT_NAME"

// orphanPVCGCRunnable builds the S-139 manager runnable: one sweep at
// startup, then a fixed-interval sweep until the context ends.
// orphanBrowserGCRunnable sweeps per-agent browser objects whose Agent is
// gone, at start and every 15 minutes.
func orphanBrowserGCRunnable(mgr manager.Manager, cfg controller.BrowserConfig) manager.Runnable {
	gc := &controller.OrphanBrowserGC{Client: mgr.GetClient(), Namespace: cfg.Namespace, NamePrefix: cfg.NamePrefix, InSquadNamespace: cfg.InSquadNamespace}
	return manager.RunnableFunc(func(ctx context.Context) error {
		sweep := func() {
			removed, err := gc.Sweep(ctx)
			if err != nil {
				ctrl.Log.Error(err, "orphan browser sweep failed")
				return
			}
			if removed > 0 {
				ctrl.Log.Info("orphan browser sweep removed per-agent browser objects", "sets", removed)
			}
		}
		sweep()
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				sweep()
			}
		}
	})
}

func orphanPVCGCRunnable(mgr manager.Manager) manager.Runnable {
	gc := &controller.OrphanPVCGC{
		Client:   mgr.GetClient(),
		Recorder: mgr.GetEventRecorderFor("skquad-workspace-gc"),
	}
	return manager.RunnableFunc(func(ctx context.Context) error {
		interval := time.Duration(envIntOrDefault("SKQUAD_ORPHAN_PVC_SWEEP_INTERVAL_MINUTES", 15)) * time.Minute
		sweep := func() {
			report, err := gc.SweepOrphanWorkspacePVCs(ctx)
			if err != nil {
				ctrl.Log.Error(err, "orphan workspace PVC sweep failed")
				return
			}
			if report.Scanned > 0 || report.Cleaned > 0 || report.Retained > 0 {
				ctrl.Log.Info("orphan workspace PVC sweep complete",
					"scanned", report.Scanned,
					"cleaned", report.Cleaned,
					"retained", report.Retained,
					"skippedInUse", report.SkippedInUse)
			}
		}
		sweep()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				sweep()
			}
		}
	})
}

// agentReconcilerFromEnv builds the Agent reconciler's env-driven settings
// that must be valid before the manager starts (S-419: the agent pod
// RuntimeClass). main fills in the manager-bound fields afterwards. Kept
// separate so a test pins the env-to-reconciler link: the RuntimeClass must
// reach the reconciler, not only the startup log line.
func agentReconcilerFromEnv(getenv func(string) string) (*controller.AgentReconciler, error) {
	runtimeClass, err := controller.AgentRuntimeClassFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	return &controller.AgentReconciler{RuntimeClassName: runtimeClass}, nil
}

func envOrDefault(name string, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envIntOrDefault(name string, fallback int) int {
	if value, err := strconv.Atoi(os.Getenv(name)); err == nil && value > 0 {
		return value
	}
	return fallback
}

// embedderImagesFromEnv builds the runtime->image map from chart-provided
// env (ADR-0013). Only non-empty entries are included, so a runtime with
// no configured image leaves the container image untouched rather than
// blanking it.
func embedderImagesFromEnv() map[controller.Runtime]string {
	src := map[controller.Runtime]string{
		controller.RuntimeCUDA:   os.Getenv("SKQUAD_EMBEDDER_IMAGE_CUDA"),
		controller.RuntimeVulkan: os.Getenv("SKQUAD_EMBEDDER_IMAGE_VULKAN"),
		controller.RuntimeCPU:    os.Getenv("SKQUAD_EMBEDDER_IMAGE_CPU"),
	}
	out := map[controller.Runtime]string{}
	for rt, img := range src {
		if strings.TrimSpace(img) != "" {
			out[rt] = strings.TrimSpace(img)
		}
	}
	return out
}
