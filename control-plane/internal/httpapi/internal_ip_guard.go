// S-359 PR-1b: legacy source-IP guard for the /internal/v1 routes served
// on the public listener (:8080).
//
// Until the internal API moves to its own authenticated listener
// (S-359 PR-2..PR-4, docs/adr: CP internal workload identity), every
// pod that can reach the api-server Service — agent pods included —
// could call /internal/v1/*. The guard closes that in one deploy: a
// request is admitted only when its TCP source IP (r.RemoteAddr; the
// X-Forwarded-For header is NEVER consulted) belongs to a Running
// tool-gateway pod in the control plane's own namespace. Agent pods run
// in squad namespaces with every capability dropped (no NET_RAW), so
// they cannot present a gateway pod's IP.
//
// Fail closed: a pod-list failure or an empty gateway set denies every
// request (403 internal_source_not_allowed) and logs at WARN with the
// source IP. The allowed set is cached for cfg.InternalIPGuardTTL and
// refreshed on demand with a single in-flight list (concurrent misses
// share one apiserver call). A source IP that misses a cache older than
// internalGuardMissRefresh forces one refresh, so a freshly started
// gateway pod is admitted within ~1s instead of a full TTL — bounded so
// an attacker spraying requests cannot turn the guard into an apiserver
// load amplifier.
//
// The drift routes (/drift-reports, /artifact-resources) are EXEMPT:
// they carry their own bearer (requireDriftIngestToken) and their
// caller runs in another namespace.
//
// The guard alone does NOT stop a confused deputy: the gateway's own
// drivers fetch URLs for agents from a gateway pod IP, which the guard
// admits. The PR-1c internal token (internal_token.go) closes that
// path; it runs before this guard and stays on when the guard is off.
//
// Pod-IP reuse window: a deleted gateway pod's IP stays in the allowed
// set until the next list (≤ TTL, capped at 10s, plus apiserver status
// lag). A pod that inherits the IP in that window passes the guard but
// still needs the token.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
)

const (
	// internalGuardMissRefresh is the minimum cache age before an
	// unknown source IP may force a refresh.
	internalGuardMissRefresh = time.Second
	// internalGuardErrorTTL is how long a failed pod list is remembered
	// (deny-all) before the next request retries the list.
	internalGuardErrorTTL = time.Second
	// internalGuardListTimeout bounds one pod list.
	internalGuardListTimeout = 3 * time.Second

	// Audit/caller descriptions for the internal API. No per-workload
	// identity exists yet (S-359 PR-2 adds one; PR-1c's internal token
	// is a shared secret): these record HOW the caller was admitted,
	// never a claimed identity.
	internalCallerGuarded   = "tool-gateway (internal token, source-ip-guarded)"
	internalCallerUnguarded = "internal caller (internal token, source-ip guard disabled)"
)

var errInternalGuardEmptySet = errors.New("no running tool-gateway pod")

// InternalSourceIPSource lists the pod IPs allowed to call the
// guarded /internal/v1 routes: ip → pod name. The production source
// is kube.PodIPLister; tests inject fakes through serverDeps.
type InternalSourceIPSource interface {
	RunningPodIPs(ctx context.Context) (map[string]string, error)
}

// internalIPGuard caches the allowed source-IP set.
type internalIPGuard struct {
	source InternalSourceIPSource
	ttl    time.Duration
	now    func() time.Time

	mu        sync.Mutex
	ips       map[netip.Addr]string
	fetchedAt time.Time
	lastErr   error
	inflight  chan struct{}
}

func newInternalIPGuard(source InternalSourceIPSource, ttl time.Duration, now func() time.Time) *internalIPGuard {
	if ttl <= 0 {
		ttl = time.Duration(config.DefaultInternalIPGuardTTLSeconds) * time.Second
	}
	if now == nil {
		now = time.Now
	}
	return &internalIPGuard{source: source, ttl: ttl, now: now}
}

// internalGuardDecision is the outcome of one admit check.
type internalGuardDecision struct {
	allowed bool
	reason  string // metrics reason label
	pod     string // matched gateway pod (allowed only)
	ip      string // parsed source IP ("" when unparseable)
}

// admit decides whether remoteAddr belongs to a Running gateway pod.
func (g *internalIPGuard) admit(ctx context.Context, remoteAddr string) internalGuardDecision {
	addr, ok := sourceAddr(remoteAddr)
	if !ok {
		return internalGuardDecision{reason: "bad_remote_addr"}
	}
	d := internalGuardDecision{ip: addr.String()}
	pod, found, err := g.lookup(ctx, addr)
	switch {
	case err != nil && errors.Is(err, errInternalGuardEmptySet):
		d.reason = "empty_set"
	case err != nil:
		d.reason = "list_error"
	case !found:
		d.reason = "not_gateway_pod"
	default:
		d.allowed, d.reason, d.pod = true, "gateway_pod", pod
	}
	return d
}

// lookup resolves addr against the cached set, refreshing it when it
// is stale (TTL), failed (error TTL) or missing addr (miss refresh).
func (g *internalIPGuard) lookup(ctx context.Context, addr netip.Addr) (string, bool, error) {
	if g.needsRefresh(addr) {
		g.refresh(ctx)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastErr != nil {
		return "", false, g.lastErr
	}
	if len(g.ips) == 0 {
		return "", false, errInternalGuardEmptySet
	}
	pod, found := g.ips[addr]
	return pod, found, nil
}

func (g *internalIPGuard) needsRefresh(addr netip.Addr) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fetchedAt.IsZero() {
		return true
	}
	age := g.now().Sub(g.fetchedAt)
	if g.lastErr != nil {
		return age >= internalGuardErrorTTL
	}
	if age >= g.ttl {
		return true
	}
	_, found := g.ips[addr]
	return !found && age >= internalGuardMissRefresh
}

// refresh lists the gateway pod IPs once; concurrent callers wait on
// the single in-flight list (singleflight). The list runs on a context
// detached from the request's cancellation so one aborted request
// cannot poison the shared result.
func (g *internalIPGuard) refresh(ctx context.Context) {
	g.mu.Lock()
	if ch := g.inflight; ch != nil {
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		}
		return
	}
	ch := make(chan struct{})
	g.inflight = ch
	g.mu.Unlock()

	listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), internalGuardListTimeout)
	raw, err := g.source.RunningPodIPs(listCtx)
	cancel()

	ips := make(map[netip.Addr]string, len(raw))
	for ip, pod := range raw {
		if a, ok := parseIP(ip); ok {
			ips[a] = pod
		}
	}

	g.mu.Lock()
	g.fetchedAt = g.now()
	if err != nil {
		// Fail closed: a failed list never keeps serving a stale set.
		g.ips, g.lastErr = nil, err
		slog.Warn("internal ip guard: tool-gateway pod list failed; denying /internal/v1 until it recovers", "error", err)
	} else {
		g.ips, g.lastErr = ips, nil
	}
	g.inflight = nil
	close(ch)
	g.mu.Unlock()
}

// sourceAddr extracts the TCP peer IP from r.RemoteAddr ("ip:port" or
// a bare ip), normalising IPv4-mapped IPv6 and dropping any zone.
func sourceAddr(remoteAddr string) (netip.Addr, bool) {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	return parseIP(host)
}

func parseIP(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

// internalCaller records how an /internal/v1 request was admitted, for
// audit rows (S-359: audit the real caller, never a claimed identity).
type internalCaller struct {
	actor      string // internalCallerGuarded | internalCallerUnguarded | workload (internalCallerWorkloadFmt)
	pod        string // matched gateway pod when guarded
	remoteAddr string // r.RemoteAddr as seen by the server
	// workload / role: the TokenReview-authenticated ServiceAccount
	// username and its role (internal listener only, S-359 release N).
	workload string
	role     string
}

type internalCallerKey struct{}

// internalCallerFrom returns the admission record for r. Requests that
// never passed the guard middleware (unit tests calling handlers
// directly) are described as unguarded.
func internalCallerFrom(r *http.Request) internalCaller {
	if c, ok := r.Context().Value(internalCallerKey{}).(internalCaller); ok {
		return c
	}
	return internalCaller{actor: internalCallerUnguarded, remoteAddr: r.RemoteAddr}
}

// requireInternalSource is the PR-1b middleware on every gateway-facing
// /internal/v1 route. Guard off (nil) passes through, recording the
// caller as unguarded. It runs after requireInternalToken, which is
// never switched off with the guard.
func (s *Server) requireInternalSource(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.internalGuard == nil {
			caller := internalCaller{actor: internalCallerUnguarded, remoteAddr: r.RemoteAddr}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), internalCallerKey{}, caller)))
			return
		}
		d := s.internalGuard.admit(r.Context(), r.RemoteAddr)
		if !d.allowed {
			metrics.InternalIPGuardDecisions.WithLabelValues("denied", d.reason).Inc()
			slog.Warn("internal ip guard denied request",
				"source_ip", d.ip, "remote_addr", r.RemoteAddr, "method", r.Method, "path", r.URL.Path, "reason", d.reason)
			writeError(w, http.StatusForbidden, "internal_source_not_allowed", "caller is not an allowed internal service")
			return
		}
		metrics.InternalIPGuardDecisions.WithLabelValues("allowed", d.reason).Inc()
		caller := internalCaller{actor: internalCallerGuarded, pod: d.pod, remoteAddr: r.RemoteAddr}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), internalCallerKey{}, caller)))
	})
}

// internalGuardWarnOnce makes the "guard disabled" startup warning loud
// but once per process (newServer runs once in production, many times
// in tests).
var internalGuardWarnOnce sync.Once

// resolveInternalIPGuard builds the guard for newServer:
//   - an injected source (tests) always enables the guard;
//   - otherwise the guard follows cfg.InternalIPGuardActive(): off in
//     dev/memory mode (K8s disabled) or when explicitly disabled, with a
//     loud one-time WARN;
//   - on, but the pod lister cannot be built ⇒ a guard whose source
//     always errors (fail closed: every guarded route answers 403).
func resolveInternalIPGuard(cfg *config.Config, deps serverDeps) *internalIPGuard {
	ttl := time.Duration(config.DefaultInternalIPGuardTTLSeconds) * time.Second
	if cfg != nil && cfg.InternalIPGuardTTL > 0 {
		ttl = cfg.InternalIPGuardTTL
	}
	if deps.internalSourceIPs != nil {
		return newInternalIPGuard(deps.internalSourceIPs, ttl, deps.internalGuardNow)
	}
	if cfg == nil || !cfg.InternalIPGuardActive() {
		internalGuardWarnOnce.Do(func() {
			reason := "kubernetes disabled (dev/memory mode)"
			if cfg != nil && cfg.InternalIPGuard == config.InternalIPGuardDisabled {
				reason = "SKQUAD_INTERNAL_IP_GUARD=disabled"
			}
			slog.Warn("S-359: /internal/v1 source-IP guard is OFF — any pod that can reach this listener and holds the internal token can call the internal API (credentials, confirmations, usage). The internal-token check stays on. Never run like this in a shared cluster.",
				"reason", reason)
		})
		return nil
	}
	lister, err := kube.NewPodIPLister(cfg, cfg.InternalIPGuardSelector)
	if err != nil {
		slog.Error("S-359: /internal/v1 source-IP guard cannot list tool-gateway pods; failing closed (every guarded internal route answers 403)", "error", err)
		return newInternalIPGuard(failingSourceIPs{err: err}, ttl, deps.internalGuardNow)
	}
	slog.Info("S-359: /internal/v1 source-IP guard enabled",
		"namespace", cfg.K8sNamespace, "selector", cfg.InternalIPGuardSelector, "ttl", ttl)
	return newInternalIPGuard(lister, ttl, deps.internalGuardNow)
}

// failingSourceIPs is the fail-closed source used when the guard is on
// but its pod lister could not be constructed.
type failingSourceIPs struct{ err error }

func (f failingSourceIPs) RunningPodIPs(context.Context) (map[string]string, error) {
	return nil, f.err
}
