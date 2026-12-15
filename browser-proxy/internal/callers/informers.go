package callers

// Kubernetes wiring for Index: read-only informers on pods (filtered by
// each role label, so the proxy never lists other pods) and on Squad
// resources (ADR-0029 D4). RBAC: get/list/watch on pods and
// squads.skquad.io.

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

// SquadResource is the Squad custom resource.
var SquadResource = schema.GroupVersionResource{Group: "skquad.io", Version: "v1", Resource: "squads"}

// resync is how often informers replay their cache to the handlers, a
// backstop for a missed event.
const resync = 10 * time.Minute

// Start runs the informers until ctx ends, filling idx. It returns once
// every cache has synced, or an error when they do not sync within
// syncTimeout (the caller should exit: a proxy that cannot identify
// callers must not serve them).
func Start(ctx context.Context, cfg *rest.Config, idx *Index, syncTimeout time.Duration) error {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("kubernetes client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("dynamic client: %w", err)
	}
	var synced []cache.InformerSynced
	for _, selector := range []string{
		AgentNameLabel + "=" + AgentNameValue,
		BrowserCompLabel + "=" + BrowserCompValue,
	} {
		f := informers.NewSharedInformerFactoryWithOptions(cs, resync,
			informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = selector }))
		inf := f.Core().V1().Pods().Informer()
		if _, err := inf.AddEventHandler(podHandler(idx)); err != nil {
			return err
		}
		f.Start(ctx.Done())
		synced = append(synced, inf.HasSynced)
	}
	df := dynamicinformer.NewDynamicSharedInformerFactory(dyn, resync)
	sinf := df.ForResource(SquadResource).Informer()
	if _, err := sinf.AddEventHandler(squadHandler(idx)); err != nil {
		return err
	}
	df.Start(ctx.Done())
	synced = append(synced, sinf.HasSynced)

	syncCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if !cache.WaitForCacheSync(syncCtx.Done(), synced...) {
		return errors.New("pod and squad caches did not sync")
	}
	return nil
}

func podHandler(idx *Index) cache.ResourceEventHandlerFuncs {
	return cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { upsertPodObj(idx, obj) },
		UpdateFunc: func(_, obj any) { upsertPodObj(idx, obj) },
		DeleteFunc: func(obj any) {
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if p, ok := obj.(*corev1.Pod); ok {
				idx.DeletePod(p.Namespace, p.Name)
			}
		},
	}
}

func upsertPodObj(idx *Index, obj any) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return
	}
	idx.UpsertPod(PodFromObject(p))
}

// PodFromObject keeps a pod's IPs only while it is Running and not being
// deleted: an IP freed by a finished pod may be reassigned, and a
// mapping must never outlive the pod (ADR-0029 D4).
func PodFromObject(p *corev1.Pod) Pod {
	out := Pod{Namespace: p.Namespace, Name: p.Name, Labels: p.Labels}
	if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
		return out
	}
	for _, ip := range p.Status.PodIPs {
		if ip.IP != "" {
			out.IPs = append(out.IPs, ip.IP)
		}
	}
	if len(out.IPs) == 0 && p.Status.PodIP != "" {
		out.IPs = []string{p.Status.PodIP}
	}
	return out
}

func squadHandler(idx *Index) cache.ResourceEventHandlerFuncs {
	return cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { upsertSquadObj(idx, obj) },
		UpdateFunc: func(_, obj any) { upsertSquadObj(idx, obj) },
		DeleteFunc: func(obj any) {
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				idx.DeleteSquad(t.Key)
				return
			}
			if u, ok := obj.(*unstructured.Unstructured); ok {
				idx.DeleteSquad(u.GetNamespace() + "/" + u.GetName())
			}
		},
	}
}

func upsertSquadObj(idx *Index, obj any) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return
	}
	idx.UpsertSquad(u.GetNamespace()+"/"+u.GetName(), SquadFromObject(u))
}

// SquadFromObject reads the fields the rules need. The workload
// namespace follows the operator's SquadNamespace: spec.namespace, else
// "squad-" + spec.squadId, else "squad-" + the resource name. Hosts that
// are not strings are skipped; the control plane validates the list.
func SquadFromObject(u *unstructured.Unstructured) Squad {
	s := Squad{Name: u.GetName()}
	s.SquadID, _, _ = unstructured.NestedString(u.Object, "spec", "squadId")
	ns, _, _ := unstructured.NestedString(u.Object, "spec", "namespace")
	switch {
	case ns != "":
		s.Namespace = ns
	case s.SquadID != "":
		s.Namespace = "squad-" + s.SquadID
	default:
		s.Namespace = "squad-" + s.Name
	}
	hosts, _, _ := unstructured.NestedSlice(u.Object, "spec", "operatingModel", "egress", "hosts")
	for _, h := range hosts {
		if str, ok := h.(string); ok {
			s.Hosts = append(s.Hosts, str)
		}
	}
	return s
}
