package boundary

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// S-364: ProbeVerifier proves the gateway's egress NetworkPolicy is
// ENFORCED, not merely present, the same way the agent netpol-guard does
// (operator/internal/controller, chart agentNetpolGuard): it dials a
// canary that the gateway's own NetworkPolicy must block and confirms the
// fence only after RequiredBlocked consecutive blocked dials.
//
// The default canary is the Kubernetes API Service
// (kubernetes.default.svc:443). It is always up and cluster-internal, and
// the gateway policy admits neither the service CIDR on 443 (pre-DNAT)
// nor node-ip:6443 (post-DNAT). The gateway itself never needs the API.
//
// Dial outcomes:
//   - TCP connect succeeds  → fence ABSENT: applied=false at once and the
//     blocked streak resets (fail closed, including a fence deleted after
//     startup).
//   - timeout, refused, host/network unreachable → blocked: streak+1.
//     NetworkPolicy implementations either drop (timeout) or reject
//     (refused / ICMP unreachable).
//   - DNS failure or any other error → inconclusive: the streak and the
//     applied flag are unchanged, so a DNS blip can neither fabricate a
//     healthy fence nor flap it.
//
// The result is cached and refreshed by Run; Verify is a mutex-guarded
// read and never dials, so it is cheap enough to call per request. The
// freshness check runs against the last CONCLUSIVE result (S-364
// follow-up): if no reachable/blocked outcome has been seen for longer
// than staleAfter (3× Interval + DialTimeout), Verify reports not
// applied. That covers both a stalled probe loop and a long run of
// inconclusive results (e.g. a DNS outage), during which a removed fence
// would otherwise go unnoticed while the cached "applied" stayed true.
//
// The probe proves NetworkPolicy enforcement for the canary path only.
// It does not by itself prove the rest of the gateway policy (for
// example that toolGateway.clusterCIDRs covers the real pod/service
// ranges).
type ProbeVerifier struct {
	canary          string
	interval        time.Duration
	fastInterval    time.Duration
	dialTimeout     time.Duration
	requiredBlocked int
	dial            DialFunc
	now             func() time.Time

	mu             sync.Mutex
	streak         int       // consecutive blocked dials
	applied        bool      // confirmed and not since contradicted
	lastProbe      time.Time // last probe of any outcome; zero until the first
	lastConclusive time.Time // last reachable/blocked outcome; staleness is measured from here
	lastNote       string
	// lastInconclusive is the reason of the latest probe when it was
	// inconclusive, "" when the latest probe was conclusive.
	lastInconclusive string
	// staleLogged suppresses repeat "fence unconfirmed" logs during one
	// inconclusive run.
	staleLogged bool
}

// DialFunc matches (*net.Dialer).DialContext; tests inject fakes.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// ProbeOptions configures a ProbeVerifier. Zero values take defaults.
type ProbeOptions struct {
	Canary          string        // host:port, default DefaultProbeCanary
	Interval        time.Duration // steady-state re-check, default 10s
	FastInterval    time.Duration // until first confirmation, default 500ms
	DialTimeout     time.Duration // per dial, default 2s
	RequiredBlocked int           // consecutive blocked dials, default 3
	Dial            DialFunc      // default net.Dialer.DialContext
	Now             func() time.Time
}

// Defaults for ProbeOptions.
const (
	DefaultProbeCanary          = "kubernetes.default.svc:443"
	DefaultProbeInterval        = 10 * time.Second
	DefaultProbeFastInterval    = 500 * time.Millisecond
	DefaultProbeDialTimeout     = 2 * time.Second
	DefaultProbeRequiredBlocked = 3
)

// NewProbeVerifier validates opts and builds a verifier. Call Run to
// start probing; until then Verify reports not applied.
func NewProbeVerifier(opts ProbeOptions) (*ProbeVerifier, error) {
	if opts.Canary == "" {
		opts.Canary = DefaultProbeCanary
	}
	if _, port, err := net.SplitHostPort(opts.Canary); err != nil || port == "" {
		return nil, fmt.Errorf("boundary probe canary must be host:port, got %q", opts.Canary)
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
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &ProbeVerifier{
		canary:          opts.Canary,
		interval:        opts.Interval,
		fastInterval:    opts.FastInterval,
		dialTimeout:     opts.DialTimeout,
		requiredBlocked: opts.RequiredBlocked,
		dial:            opts.Dial,
		now:             opts.Now,
		lastNote:        "probe not run yet",
	}, nil
}

// staleAfter is how old the last conclusive probe result may be before
// Verify stops trusting it.
func (p *ProbeVerifier) staleAfter() time.Duration { return 3*p.interval + p.dialTimeout }

// Verify returns the cached fence state. It never dials and does no I/O
// (one mutex, no syscalls), so the HTTP layer calls it on every tool
// dispatch.
func (p *ProbeVerifier) Verify(context.Context) FenceState {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	fs := FenceState{
		Applied:   p.applied,
		Verifier:  "probe",
		CheckedAt: now.UTC().Format(time.RFC3339),
		Note:      fmt.Sprintf("canary %s: %s (blocked streak %d/%d)", p.canary, p.lastNote, p.streak, p.requiredBlocked),
	}
	if p.lastConclusive.IsZero() {
		fs.Applied = false
		return fs
	}
	if age := now.Sub(p.lastConclusive); age > p.staleAfter() {
		fs.Applied = false
		fs.Note = p.staleNote(now, age)
	}
	return fs
}

// staleNote explains why a once-conclusive result is no longer trusted.
// Callers hold p.mu.
func (p *ProbeVerifier) staleNote(now time.Time, age time.Duration) string {
	if p.lastInconclusive != "" && now.Sub(p.lastProbe) <= p.staleAfter() {
		// The loop is alive but has seen only inconclusive results.
		return fmt.Sprintf("canary %s inconclusive for %s (last error: %s), longer than %s; fence unconfirmed",
			p.canary, age.Truncate(time.Second), p.lastInconclusive, p.staleAfter())
	}
	return fmt.Sprintf("canary %s: last conclusive probe %s ago exceeds %s; fence unconfirmed",
		p.canary, age.Truncate(time.Second), p.staleAfter())
}

// Run probes until ctx is done: back to back (FastInterval) until the
// fence is confirmed, then every Interval.
func (p *ProbeVerifier) Run(ctx context.Context) {
	for {
		p.ProbeOnce(ctx)
		p.mu.Lock()
		wait := p.interval
		if !p.applied {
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

// ProbeOnce dials the canary once and updates the cached state.
func (p *ProbeVerifier) ProbeOnce(ctx context.Context) {
	dctx, cancel := context.WithTimeout(ctx, p.dialTimeout)
	conn, err := p.dial(dctx, "tcp", p.canary)
	cancel()
	if conn != nil {
		_ = conn.Close()
	}
	if err != nil && ctx.Err() != nil {
		// Shutting down: the caller's cancellation says nothing about
		// the fence.
		return
	}
	outcome, why := classifyDial(err)

	p.mu.Lock()
	defer p.mu.Unlock()
	wasApplied := p.applied
	now := p.now()
	p.lastProbe = now
	wasStale := p.staleLogged
	if outcome != outcomeInconclusive {
		p.lastConclusive = now
		p.lastInconclusive = ""
		p.staleLogged = false
	}
	switch outcome {
	case outcomeReachable:
		p.streak = 0
		p.applied = false
		p.lastNote = "REACHABLE: egress fence is not enforced"
	case outcomeBlocked:
		p.streak++
		if p.streak >= p.requiredBlocked {
			p.applied = true
		}
		p.lastNote = "blocked (" + why + ")"
	case outcomeInconclusive:
		p.lastNote = "inconclusive (" + why + "); state unchanged"
		p.lastInconclusive = why
		if age := now.Sub(p.lastConclusive); p.applied && !p.staleLogged && age > p.staleAfter() {
			p.staleLogged = true
			log.Printf("boundary: egress fence UNCONFIRMED: canary %s inconclusive for %s (last error: %s); gateway not ready",
				p.canary, age.Truncate(time.Second), why)
		}
	}
	switch {
	case wasApplied && !p.applied:
		log.Printf("boundary: egress fence LOST: canary %s reachable; gateway not ready", p.canary)
	case !wasApplied && p.applied:
		log.Printf("boundary: egress fence confirmed (%d consecutive blocked dials to %s)", p.streak, p.canary)
	case outcome == outcomeReachable:
		log.Printf("boundary: canary %s reachable: egress fence not enforced; gateway not ready", p.canary)
	case wasStale && outcome == outcomeBlocked && p.applied:
		// Close the "UNCONFIRMED" episode in the logs.
		log.Printf("boundary: egress fence re-confirmed: canary %s blocked (%s) after an inconclusive period", p.canary, why)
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
