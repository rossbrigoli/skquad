package boundary

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// S-364: ProbeVerifier proves the gateway's egress NetworkPolicy is
// ENFORCED, not merely present, the same way the agent netpol-guard does
// (operator/internal/controller, chart agentNetpolGuard): it dials one or
// more canaries that the gateway's own NetworkPolicy must block and
// confirms the fence only after RequiredBlocked consecutive blocked dials
// to EACH of them.
//
// Canaries:
//   - Default: the Kubernetes API Service (kubernetes.default.svc:443).
//     The gateway policy admits neither the service CIDR on 443
//     (pre-DNAT) nor node-ip:6443 (post-DNAT). This proves only the port
//     rule, and on managed clusters whose API server listens on 443
//     outside the cluster CIDRs it is legitimately reachable.
//   - Dedicated fence canary (chart toolGateway.fenceCanary, S-364 step
//     1; it REPLACES the API Service canary): pods in the release
//     namespace listening on 80 and 443 behind a headless Service,
//     probed as two targets (<svc>.<ns>.svc:80 and :443, resolved through
//     the pod's DNS search path like kubernetes.default.svc). Their IPs
//     lie in the pod CIDR, so only the toolGateway.clusterCIDRs exclusion
//     from the 0.0.0.0/0:80,443 rule can block them: a blocked result
//     proves the POD CIDR is excluded (the service-CIDR entries are not
//     exercised; a headless Service has no ClusterIP). Headless also
//     means no kube-proxy REJECT path, and a canary with no ready pods is
//     a DNS failure, i.e. inconclusive. Residual false "blocked": a dial
//     to a pod IP from a cached DNS answer after that pod died. The
//     canary drains on SIGTERM (keeps accepting) to cover planned
//     terminations; for unplanned pod loss the window is up to the DNS
//     TTL. The probe resolves each canary name itself and dials EVERY
//     resolved IP (a plain dial would give the first address the whole
//     2s budget, so one dead IP could hide a live one): a target is
//     reachable if any IP connects and blocked only if every IP is
//     blocked. With replicas > 1 one live canary pod therefore suffices
//     to detect a missing fence; only if every resolved IP is dead at
//     once can a false "blocked" be recorded.
//
// Every target keeps its own state. Dial outcomes per target:
//   - TCP connect succeeds → fence ABSENT for that path: the target's
//     streak resets and the fence is reported not applied at once (fail
//     closed, including a fence deleted after startup).
//   - timeout, refused, host/network unreachable → blocked: streak+1.
//     NetworkPolicy implementations either drop (timeout) or reject
//     (refused / ICMP unreachable).
//   - DNS failure or any other error → inconclusive: the target's streak
//     and applied flag are unchanged, so a DNS blip can neither fabricate
//     a healthy fence nor flap it.
//
// The combined fence is applied only when EVERY target is applied (its
// own streak reached RequiredBlocked and no reachable dial since) AND
// every target has a CONCLUSIVE (reachable/blocked) result no older than
// staleAfter (3× Interval + DialTimeout). That covers a stalled probe
// loop and a long run of inconclusive results for any one target (e.g.
// the canary pod gone, or a DNS outage), during which a removed fence
// would otherwise go unnoticed while the cached "applied" stayed true.
//
// The result is cached and refreshed by Run; Verify is a mutex-guarded
// read and never dials.
type ProbeVerifier struct {
	interval        time.Duration
	fastInterval    time.Duration
	dialTimeout     time.Duration
	requiredBlocked int
	dial            DialFunc
	lookup          LookupFunc // nil: dial host:port directly (tests)
	now             func() time.Time

	mu      sync.Mutex
	targets []*probeTarget // fixed at construction; fields guarded by mu
}

// probeTarget is the per-canary state. Guarded by ProbeVerifier.mu.
type probeTarget struct {
	addr           string
	streak         int       // consecutive blocked dials
	applied        bool      // confirmed and not since contradicted
	lastProbe      time.Time // last probe of any outcome; zero until the first
	lastConclusive time.Time // last reachable/blocked outcome; staleness is measured from here
	// note is the formatted per-target note ("canary <addr>: <detail>
	// (blocked streak n/m)"), rebuilt only when a probe result is
	// recorded so that Verify, which runs on every tool dispatch, does no
	// formatting on the fresh path.
	note string
	// lastInconclusive is the reason of the latest probe when it was
	// inconclusive, "" when the latest probe was conclusive.
	lastInconclusive string
	// staleLogged suppresses repeat "fence unconfirmed" logs during one
	// inconclusive run.
	staleLogged bool
}

// DialFunc matches (*net.Dialer).DialContext; tests inject fakes.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// LookupFunc matches (*net.Resolver).LookupHost.
type LookupFunc func(ctx context.Context, host string) ([]string, error)

// maxProbeIPs bounds how many resolved addresses one target dials.
const maxProbeIPs = 8

// ProbeOptions configures a ProbeVerifier. Zero values take defaults.
type ProbeOptions struct {
	// Canary is one host:port or a comma-separated list of up to
	// MaxProbeCanaries host:port targets. Default DefaultProbeCanary.
	Canary          string
	Interval        time.Duration // steady-state re-check, default 10s
	FastInterval    time.Duration // until first confirmation, default 500ms
	DialTimeout     time.Duration // per dial, default 2s
	RequiredBlocked int           // consecutive blocked dials per target, default 3
	Dial            DialFunc      // default net.Dialer.DialContext
	// Lookup resolves canary hosts so every address is dialled. Default
	// net.DefaultResolver.LookupHost when Dial is also defaulted; when a
	// test injects Dial without Lookup, host:port is dialled as is.
	Lookup LookupFunc
	Now    func() time.Time
}

// Defaults for ProbeOptions.
const (
	DefaultProbeCanary          = "kubernetes.default.svc:443"
	DefaultProbeInterval        = 10 * time.Second
	DefaultProbeFastInterval    = 500 * time.Millisecond
	DefaultProbeDialTimeout     = 2 * time.Second
	DefaultProbeRequiredBlocked = 3
	// MaxProbeCanaries bounds the canary list: every target is dialled
	// each round, so the list is meant for a handful of addresses.
	MaxProbeCanaries = 4
)

// ParseCanaries splits a canary setting into its host:port targets. A
// single host:port (the pre-S-364-step-1 form) yields one target; a
// comma-separated list yields several. Whitespace around entries is
// ignored. Empty entries, entries that are not host:port with a
// non-empty host and port, duplicates and more than MaxProbeCanaries
// entries are errors.
func ParseCanaries(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	if len(parts) > MaxProbeCanaries {
		return nil, fmt.Errorf("at most %d canaries allowed, got %d", MaxProbeCanaries, len(parts))
	}
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		host, port, err := net.SplitHostPort(p)
		if err != nil || host == "" || port == "" {
			return nil, fmt.Errorf("canary must be host:port, got %q", p)
		}
		if seen[p] {
			return nil, fmt.Errorf("duplicate canary %q", p)
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// NewProbeVerifier validates opts and builds a verifier. Call Run to
// start probing; until then Verify reports not applied.
func NewProbeVerifier(opts ProbeOptions) (*ProbeVerifier, error) {
	if opts.Canary == "" {
		opts.Canary = DefaultProbeCanary
	}
	addrs, err := ParseCanaries(opts.Canary)
	if err != nil {
		return nil, fmt.Errorf("boundary probe: %w", err)
	}
	if opts.Interval == 0 {
		opts.Interval = DefaultProbeInterval
	}
	if opts.FastInterval == 0 {
		opts.FastInterval = DefaultProbeFastInterval
	}
	if opts.DialTimeout == 0 {
		opts.DialTimeout = DefaultProbeDialTimeout
	}
	if opts.RequiredBlocked == 0 {
		opts.RequiredBlocked = DefaultProbeRequiredBlocked
	}
	if opts.Interval < 0 || opts.FastInterval < 0 || opts.DialTimeout < 0 || opts.RequiredBlocked < 0 {
		return nil, errors.New("boundary probe intervals, timeout and required count must be positive")
	}
	if opts.Dial == nil {
		d := &net.Dialer{}
		opts.Dial = d.DialContext
		if opts.Lookup == nil {
			opts.Lookup = net.DefaultResolver.LookupHost
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	p := &ProbeVerifier{
		interval:        opts.Interval,
		fastInterval:    opts.FastInterval,
		dialTimeout:     opts.DialTimeout,
		requiredBlocked: opts.RequiredBlocked,
		dial:            opts.Dial,
		lookup:          opts.Lookup,
		now:             opts.Now,
	}
	for _, a := range addrs {
		t := &probeTarget{addr: a}
		p.setNote(t, "probe not run yet")
		p.targets = append(p.targets, t)
	}
	return p, nil
}

// staleAfter is how old a target's last conclusive probe result may be
// before Verify stops trusting it.
func (p *ProbeVerifier) staleAfter() time.Duration { return 3*p.interval + p.dialTimeout }

// setNote rebuilds a target's cached note. Callers hold p.mu (or own t
// exclusively, during construction).
func (p *ProbeVerifier) setNote(t *probeTarget, detail string) {
	t.note = fmt.Sprintf("canary %s: %s (blocked streak %d/%d)", t.addr, detail, t.streak, p.requiredBlocked)
}

// Verify returns the cached fence state. It never dials and does no I/O
// (one mutex, no syscalls), so the HTTP layer calls it on every tool
// dispatch. Per-target notes are pre-formatted when results are
// recorded; only a stale target's note is formatted here.
func (p *ProbeVerifier) Verify(context.Context) FenceState {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	fs := FenceState{
		Applied:   true,
		Verifier:  "probe",
		CheckedAt: now.UTC().Format(time.RFC3339),
	}
	if len(p.targets) == 1 {
		fs.Applied, fs.Note = p.targetState(p.targets[0], now)
		return fs
	}
	notes := make([]string, len(p.targets))
	for i, t := range p.targets {
		ok, note := p.targetState(t, now)
		fs.Applied = fs.Applied && ok
		notes[i] = note
	}
	fs.Note = strings.Join(notes, "; ")
	return fs
}

// targetState reports whether one target currently vouches for the
// fence, and why. Callers hold p.mu.
func (p *ProbeVerifier) targetState(t *probeTarget, now time.Time) (bool, string) {
	if t.lastConclusive.IsZero() {
		return false, t.note
	}
	if age := now.Sub(t.lastConclusive); age > p.staleAfter() {
		if t.lastInconclusive != "" && now.Sub(t.lastProbe) <= p.staleAfter() {
			// The loop is alive but has seen only inconclusive results.
			return false, fmt.Sprintf("canary %s inconclusive for %s (last error: %s), longer than %s; fence unconfirmed",
				t.addr, age.Truncate(time.Second), t.lastInconclusive, p.staleAfter())
		}
		return false, fmt.Sprintf("canary %s: last conclusive probe %s ago exceeds %s; fence unconfirmed",
			t.addr, age.Truncate(time.Second), p.staleAfter())
	}
	return t.applied, t.note
}

// allApplied reports whether every target is confirmed, ignoring
// staleness (that is Verify's job). Callers hold p.mu.
func (p *ProbeVerifier) allApplied() bool {
	for _, t := range p.targets {
		if !t.applied {
			return false
		}
	}
	return true
}

// Run probes until ctx is done: back to back (FastInterval) until the
// fence is confirmed on every target, then every Interval.
func (p *ProbeVerifier) Run(ctx context.Context) {
	for {
		p.ProbeOnce(ctx)
		p.mu.Lock()
		wait := p.interval
		if !p.allApplied() {
			wait = p.fastInterval
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// probeOutcome classifies one dial.
type probeOutcome int

const (
	outcomeReachable probeOutcome = iota
	outcomeBlocked
	outcomeInconclusive
)

// ProbeOnce dials every canary once (concurrently, so a round takes at
// most one DialTimeout) and updates the cached state.
func (p *ProbeVerifier) ProbeOnce(ctx context.Context) {
	errs := make([]error, len(p.targets))
	var wg sync.WaitGroup
	for i, t := range p.targets {
		wg.Add(1)
		go func(i int, addr string) {
			defer wg.Done()
			errs[i] = p.dialTarget(ctx, addr)
		}(i, t.addr) // addr is immutable after construction
	}
	wg.Wait()

	p.mu.Lock()
	defer p.mu.Unlock()
	wasAll := p.allApplied()
	now := p.now()
	for i, t := range p.targets {
		if errs[i] != nil && ctx.Err() != nil {
			// Shutting down: the caller's cancellation says nothing
			// about the fence.
			continue
		}
		outcome, why := classifyDial(errs[i])
		p.record(t, outcome, why, now)
	}
	if !wasAll && p.allApplied() {
		parts := make([]string, 0, len(p.targets))
		for _, t := range p.targets {
			parts = append(parts, fmt.Sprintf("%s %d/%d", t.addr, t.streak, p.requiredBlocked))
		}
		log.Printf("boundary: egress fence confirmed (consecutive blocked dials: %s)", strings.Join(parts, ", "))
	}
}

// dialOnce dials one address with the per-dial timeout. nil = connected.
func (p *ProbeVerifier) dialOnce(ctx context.Context, addr string) error {
	dctx, cancel := context.WithTimeout(ctx, p.dialTimeout)
	defer cancel()
	conn, err := p.dial(dctx, "tcp", addr)
	if conn != nil {
		_ = conn.Close()
	}
	return err
}

// dialTarget probes one canary target. A hostname is resolved and every
// address (up to maxProbeIPs) is dialled concurrently: nil if any
// connects (reachable); a blocked error only if every address is blocked;
// otherwise the first inconclusive error. A resolver failure or an empty
// answer is a *net.DNSError, so it classifies as inconclusive.
func (p *ProbeVerifier) dialTarget(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || p.lookup == nil || net.ParseIP(host) != nil {
		return p.dialOnce(ctx, addr)
	}
	ips, err := p.resolveTarget(ctx, host)
	if err != nil {
		return err
	}
	return mergeDialErrors(p.dialAll(ctx, ips, port))
}

// resolveTarget looks the canary host up (at most maxProbeIPs answers).
// Every failure is a *net.DNSError, so it classifies as inconclusive.
func (p *ProbeVerifier) resolveTarget(ctx context.Context, host string) ([]string, error) {
	lctx, cancel := context.WithTimeout(ctx, p.dialTimeout)
	ips, err := p.lookup(lctx, host)
	cancel()
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) {
			return nil, err
		}
		return nil, &net.DNSError{Err: err.Error(), Name: host}
	}
	if len(ips) == 0 {
		return nil, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	if len(ips) > maxProbeIPs {
		ips = ips[:maxProbeIPs]
	}
	return ips, nil
}

// dialAll dials every resolved address concurrently.
func (p *ProbeVerifier) dialAll(ctx context.Context, ips []string, port string) []error {
	errs := make([]error, len(ips))
	var wg sync.WaitGroup
	for i, ip := range ips {
		wg.Add(1)
		go func(i int, a string) {
			defer wg.Done()
			errs[i] = p.dialOnce(ctx, a)
		}(i, net.JoinHostPort(ip, port))
	}
	wg.Wait()
	return errs
}

// mergeDialErrors folds per-address results: any success wins; else the
// first inconclusive error (one address we could not judge leaves the
// fence unconfirmed); else the first blocked one.
func mergeDialErrors(errs []error) error {
	var firstBlocked, firstInconclusive error
	for _, e := range errs {
		if e == nil {
			return nil
		}
		if o, _ := classifyDial(e); o == outcomeBlocked {
			if firstBlocked == nil {
				firstBlocked = e
			}
		} else if firstInconclusive == nil {
			firstInconclusive = e
		}
	}
	if firstInconclusive != nil {
		return firstInconclusive
	}
	return firstBlocked
}

// record applies one classified dial to a target. Callers hold p.mu.
func (p *ProbeVerifier) record(t *probeTarget, outcome probeOutcome, why string, now time.Time) {
	wasApplied := t.applied
	wasStale := t.staleLogged
	t.lastProbe = now
	if outcome != outcomeInconclusive {
		t.lastConclusive = now
		t.lastInconclusive = ""
		t.staleLogged = false
	}
	switch outcome {
	case outcomeReachable:
		t.streak = 0
		t.applied = false
		p.setNote(t, "REACHABLE: egress fence is not enforced")
	case outcomeBlocked:
		t.streak++
		if t.streak >= p.requiredBlocked {
			t.applied = true
		}
		p.setNote(t, "blocked ("+why+")")
	case outcomeInconclusive:
		p.setNote(t, "inconclusive ("+why+"); state unchanged")
		t.lastInconclusive = why
		if age := now.Sub(t.lastConclusive); t.applied && !t.staleLogged && age > p.staleAfter() {
			t.staleLogged = true
			log.Printf("boundary: egress fence UNCONFIRMED: canary %s inconclusive for %s (last error: %s); gateway not ready",
				t.addr, age.Truncate(time.Second), why)
		}
	}
	switch {
	case wasApplied && !t.applied:
		log.Printf("boundary: egress fence LOST: canary %s reachable; gateway not ready", t.addr)
	case outcome == outcomeReachable:
		log.Printf("boundary: canary %s reachable: egress fence not enforced; gateway not ready", t.addr)
	case wasStale && outcome == outcomeBlocked && t.applied:
		// Close the "UNCONFIRMED" episode in the logs.
		log.Printf("boundary: egress fence re-confirmed: canary %s blocked (%s) after an inconclusive period", t.addr, why)
	}
}

// classifyDial maps a dial error to an outcome. nil = connected.
func classifyDial(err error) (probeOutcome, string) {
	if err == nil {
		return outcomeReachable, "connected"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return outcomeInconclusive, "dns: " + dnsErr.Err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return outcomeBlocked, "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return outcomeBlocked, "refused"
	case errors.Is(err, syscall.EHOSTUNREACH):
		return outcomeBlocked, "host unreachable"
	case errors.Is(err, syscall.ENETUNREACH):
		return outcomeBlocked, "network unreachable"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return outcomeBlocked, "timeout"
	}
	return outcomeInconclusive, "dial error: " + err.Error()
}
