// Package kube: pod-IP lister for the S-359 PR-1b internal source-IP
// guard.
//
// The control plane lists the Running pods matching a label selector
// in its OWN namespace (the release namespace, where the tool-gateway
// runs) and returns their pod IPs. The httpapi guard admits an
// /internal/v1 request only when its TCP source IP is in that set.
// Uses the existing namespaced `pods: list` permission
// (charts/skquad/templates/api-server-rbac.yaml) and the same raw-HTTP
// + projected-token transport as PodRestarter/SecretStore — no client-go.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

// podListResponseCap bounds the pod-list body the lister will decode
// (a release namespace holds a handful of pods; 8 MiB is generous).
const podListResponseCap = 8 << 20

// PodIPLister lists the IPs of Running pods matching a label selector
// in one namespace.
type PodIPLister struct {
	baseURL   string
	namespace string
	selector  string
	tokenFile string
	client    *http.Client
}

// NewPodIPLister builds a lister for the control-plane's own namespace
// (cfg.K8sNamespace) from the shared K8s connection config. The token
// file must be readable now; it is re-read on every list so a rotated
// projected token is picked up without a restart.
func NewPodIPLister(cfg *config.Config, selector string) (*PodIPLister, error) {
	if strings.TrimSpace(selector) == "" {
		return nil, fmt.Errorf("podiplister: empty label selector")
	}
	if strings.TrimSpace(cfg.K8sNamespace) == "" {
		return nil, fmt.Errorf("podiplister: empty namespace")
	}
	if _, err := readToken(cfg.K8sTokenFile); err != nil {
		return nil, err
	}
	client, err := newK8sHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	return &PodIPLister{
		baseURL:   strings.TrimRight(cfg.K8sAPIBase, "/"),
		namespace: cfg.K8sNamespace,
		selector:  selector,
		tokenFile: cfg.K8sTokenFile,
		client:    client,
	}, nil
}

func readToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("podiplister: read token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("podiplister: empty token file %s", path)
	}
	return token, nil
}

// podListItem is the subset of a Pod the lister reads.
type podListItem struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		HostNetwork bool `json:"hostNetwork"`
	} `json:"spec"`
	Status struct {
		Phase  string `json:"phase"`
		PodIP  string `json:"podIP"`
		PodIPs []struct {
			IP string `json:"ip"`
		} `json:"podIPs"`
	} `json:"status"`
}

// RunningPodIPs returns ip → pod name for every Running, non-
// hostNetwork pod matching the selector. Any transport, HTTP or decode
// failure is an error (the caller fails closed); an empty map with a
// nil error means "no matching pod is running".
//
// hostNetwork pods are skipped: their "pod IP" is the node IP, which
// would admit every SNAT'd flow from that node.
func (l *PodIPLister) RunningPodIPs(ctx context.Context) (map[string]string, error) {
	token, err := readToken(l.tokenFile)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("labelSelector", l.selector)
	q.Set("fieldSelector", "status.phase=Running")
	path := fmt.Sprintf("/api/v1/namespaces/%s/pods?%s", url.PathEscape(l.namespace), q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("podiplister: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := l.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("podiplister: list pods: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("podiplister: list pods: HTTP %d", resp.StatusCode)
	}
	var list struct {
		Items []podListItem `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, podListResponseCap)).Decode(&list); err != nil {
		return nil, fmt.Errorf("podiplister: decode pod list: %w", err)
	}
	out := make(map[string]string, len(list.Items))
	for _, item := range list.Items {
		if item.Status.Phase != "Running" || item.Spec.HostNetwork {
			continue
		}
		if item.Status.PodIP != "" {
			out[item.Status.PodIP] = item.Metadata.Name
		}
		for _, ip := range item.Status.PodIPs {
			if ip.IP != "" {
				out[ip.IP] = item.Metadata.Name
			}
		}
	}
	return out, nil
}
