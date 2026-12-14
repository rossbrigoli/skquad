// S-431 (ADR-0026): status of the platform's own services for the
// dashboard.
//
// Each service in cfg.PlatformServices is a Deployment. The reader gets
// the Deployment (desired and ready copies, the image tag as the version)
// and lists its pods by the Deployment's selector (when the current copies
// started, restarts). Same raw-HTTP + projected-token pattern as the
// GatewayReloader. Requires RBAC: apps/deployments get, pinned by name,
// and pods list, in each service's namespace (charts api-server-rbac.yaml).
//
// The result uses plain, tool-neutral fields: the dashboard API must not
// be Kubernetes-shaped (ADR-0026), so another runtime can serve it too.

package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

// Service status values.
const (
	ServiceHealthy  = "healthy"
	ServiceDegraded = "degraded"
	ServiceDown     = "down"
	ServiceStopped  = "stopped"
	ServiceUnknown  = "unknown"
)

// ServiceStatus is one platform service as the dashboard shows it.
type ServiceStatus struct {
	ID            string
	Status        string
	Version       string
	CopiesReady   int
	CopiesDesired int
	// UpSince is when the oldest copy that is ready now last started
	// (a container restart resets it). Nil when no copy is ready.
	UpSince *time.Time
	// Restarts is the container restarts of the current copies.
	Restarts int
	// LastRestartAt is the most recent of those restarts. Nil when none.
	LastRestartAt *time.Time
}

// PlatformServiceReader reads ServiceStatus for the configured services.
type PlatformServiceReader struct {
	baseURL  string
	token    string
	client   *http.Client
	services []config.PlatformService
}

// NewPlatformServiceReader builds a reader from the in-cluster K8s
// connection config. Nil, nil when no services are configured.
func NewPlatformServiceReader(cfg *config.Config) (*PlatformServiceReader, error) {
	if len(cfg.PlatformServices) == 0 {
		return nil, nil
	}
	token, err := os.ReadFile(cfg.K8sTokenFile)
	if err != nil {
		return nil, fmt.Errorf("platform services: read token: %w", err)
	}
	client, err := newK8sHTTPClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("platform services: build client: %w", err)
	}
	return &PlatformServiceReader{
		baseURL:  strings.TrimRight(cfg.K8sAPIBase, "/"),
		token:    strings.TrimSpace(string(token)),
		client:   client,
		services: slices.Clone(cfg.PlatformServices),
	}, nil
}

// ServiceStatuses reads every configured service, in config order. A
// service whose Deployment cannot be read is reported "unknown"; one
// failure never hides the others.
func (r *PlatformServiceReader) ServiceStatuses(ctx context.Context) []ServiceStatus {
	out := make([]ServiceStatus, len(r.services))
	var wg sync.WaitGroup
	for i, svc := range r.services {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = r.serviceStatus(ctx, svc)
		}()
	}
	wg.Wait()
	return out
}

func (r *PlatformServiceReader) serviceStatus(ctx context.Context, svc config.PlatformService) ServiceStatus {
	st := ServiceStatus{ID: svc.ID, Status: ServiceUnknown}
	var dep deploymentDoc
	path := fmt.Sprintf("/apis/apps/v1/namespaces/%s/deployments/%s", url.PathEscape(svc.Namespace), url.PathEscape(svc.Deployment))
	if err := r.getJSON(ctx, path, &dep); err != nil {
		return st
	}
	st.CopiesDesired = 1
	if dep.Spec.Replicas != nil {
		st.CopiesDesired = *dep.Spec.Replicas
	}
	st.CopiesReady = dep.Status.ReadyReplicas
	if containers := dep.Spec.Template.Spec.Containers; len(containers) > 0 {
		st.Version = imageVersion(containers[0].Image)
	}
	st.Status = serviceHealth(st.CopiesReady, st.CopiesDesired)

	selector := labelSelector(dep.Spec.Selector.MatchLabels)
	if selector == "" {
		return st
	}
	var pods podListDoc
	podsPath := fmt.Sprintf("/api/v1/namespaces/%s/pods?resourceVersion=0&labelSelector=%s",
		url.PathEscape(svc.Namespace), url.QueryEscape(selector))
	if err := r.getJSON(ctx, podsPath, &pods); err != nil {
		return st
	}
	applyPodTimes(&st, pods.Items)
	return st
}

// serviceHealth maps copies to a status: all ready is healthy, some is
// degraded, none is down; a service scaled to zero is stopped.
func serviceHealth(ready, desired int) string {
	switch {
	case desired <= 0:
		return ServiceStopped
	case ready <= 0:
		return ServiceDown
	case ready < desired:
		return ServiceDegraded
	default:
		return ServiceHealthy
	}
}

// applyPodTimes fills UpSince, Restarts and LastRestartAt from the
// service's current pods (S-431; per-pod parts split out to keep the
// complexity bounded).
func applyPodTimes(st *ServiceStatus, pods []podDoc) {
	for _, pod := range pods {
		if pod.Metadata.DeletionTimestamp != nil {
			continue
		}
		st.Restarts += podRestarts(pod)
		if t := podLastRestart(pod); t != nil && (st.LastRestartAt == nil || t.After(*st.LastRestartAt)) {
			st.LastRestartAt = t
		}
		started, ready := podStarted(pod)
		if ready && started != nil && (st.UpSince == nil || started.Before(*st.UpSince)) {
			st.UpSince = started
		}
	}
}

// podRestarts is the container restart count of one pod.
func podRestarts(pod podDoc) int {
	n := 0
	for _, c := range pod.Status.ContainerStatuses {
		n += c.RestartCount
	}
	return n
}

// podLastRestart is when the pod's most recently terminated container
// finished, or nil when none did.
func podLastRestart(pod podDoc) *time.Time {
	var latest *time.Time
	for _, c := range pod.Status.ContainerStatuses {
		if t := c.LastState.Terminated; t != nil && t.FinishedAt != nil {
			if latest == nil || t.FinishedAt.After(*latest) {
				latest = t.FinishedAt
			}
		}
	}
	return latest
}

// podStarted is when the pod's newest container start is (the current
// copies' start) and whether every container is ready.
func podStarted(pod podDoc) (*time.Time, bool) {
	ready := len(pod.Status.ContainerStatuses) > 0
	var started *time.Time
	for _, c := range pod.Status.ContainerStatuses {
		ready = ready && c.Ready
		if run := c.State.Running; run != nil && run.StartedAt != nil {
			if started == nil || run.StartedAt.After(*started) {
				started = run.StartedAt
			}
		}
	}
	return started, ready
}

// imageVersion is the image tag ("ghcr.io/x/api:0.2.550" -> "0.2.550"),
// without a digest. Empty when the image has no tag.
func imageVersion(image string) string {
	image, _, _ = strings.Cut(image, "@")
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon <= slash {
		return ""
	}
	return image[colon+1:]
}

// labelSelector renders matchLabels as a sorted "k=v,..." selector.
func labelSelector(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

func (r *PlatformServiceReader) getJSON(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", bearerPrefix+r.token)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("platform services: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("platform services: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

// The fields of a Deployment and a pod list the reader uses.
type deploymentDoc struct {
	Spec struct {
		Replicas *int `json:"replicas"`
		Selector struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"selector"`
		Template struct {
			Spec struct {
				Containers []struct {
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas int `json:"readyReplicas"`
	} `json:"status"`
}

type podListDoc struct {
	Items []podDoc `json:"items"`
}

type podDoc struct {
	Metadata struct {
		DeletionTimestamp *time.Time `json:"deletionTimestamp"`
	} `json:"metadata"`
	Status struct {
		ContainerStatuses []struct {
			Ready        bool `json:"ready"`
			RestartCount int  `json:"restartCount"`
			State        struct {
				Running *struct {
					StartedAt *time.Time `json:"startedAt"`
				} `json:"running"`
			} `json:"state"`
			LastState struct {
				Terminated *struct {
					FinishedAt *time.Time `json:"finishedAt"`
				} `json:"terminated"`
			} `json:"lastState"`
		} `json:"containerStatuses"`
	} `json:"status"`
}
