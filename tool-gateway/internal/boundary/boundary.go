// Package boundary implements the fail-closed launch verification hook
// (design §5.2, OpenShell-adopted). The gateway readiness gate, and the
// per-request gate on every tool dispatch route (S-364 follow-up), require
// a positive fence-state confirmation before the gateway serves traffic.
// Verify is called per request, so implementations must not do I/O in it.
//
// Verifiers:
//   - ProbeVerifier ("probe", the default since S-364): proves the
//     gateway's egress NetworkPolicy is enforced by dialling a canary the
//     policy must block (see probe.go).
//   - StaticVerifier ("static"): reports the fence as applied without
//     checking. Explicit opt-in only, for clusters without NetworkPolicy
//     enforcement; it logs a warning while in use.
//   - NoneVerifier ("none"): always reports not applied (proves the gate
//     blocks).
package boundary

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"
	"time"
)

// FenceState describes the verification result.
type FenceState struct {
	Applied   bool   `json:"applied"`
	Verifier  string `json:"verifier"`
	CheckedAt string `json:"checked_at"`
	Note      string `json:"note,omitempty"`
}

// Verifier checks whether the network boundary (netpol fence + gateway
// path) is confirmed for this gateway instance. Implementations must be
// safe for concurrent use.
type Verifier interface {
	Verify(ctx context.Context) FenceState
}

// StaticVerifier always reports applied without checking anything. It
// exists for clusters that do not enforce NetworkPolicy; choosing it
// gives up the fence proof, so Verify logs a warning at most once per
// staticWarnEvery.
type StaticVerifier struct{}

const staticWarnEvery = 10 * time.Minute

// staticWarnedAt is the unix-nano time of the last static warning.
var staticWarnedAt atomic.Int64

func (StaticVerifier) Verify(context.Context) FenceState {
	now := time.Now()
	if last := staticWarnedAt.Load(); now.UnixNano()-last >= int64(staticWarnEvery) && staticWarnedAt.CompareAndSwap(last, now.UnixNano()) {
		log.Printf("boundary: WARNING static verifier in use: egress fence NOT verified (set SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER=probe)")
	}
	return FenceState{
		Applied:   true,
		Verifier:  "static",
		CheckedAt: now.UTC().Format(time.RFC3339),
		Note:      "placeholder: fence reported applied without verification (use the probe verifier)",
	}
}

// NoneVerifier never confirms the fence.
type NoneVerifier struct{}

func (NoneVerifier) Verify(context.Context) FenceState {
	return FenceState{
		Applied:   false,
		Verifier:  "none",
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
		Note:      "boundary verification disabled; gateway will never become ready",
	}
}

// Options selects and configures a verifier.
type Options struct {
	Kind  string // "probe" | "static" | "none"
	Probe ProbeOptions
}

// NewVerifier maps the configured kind to an implementation. An unknown
// kind is an error (fail closed, S-364): it must never fall back to a
// verifier that reports the fence applied.
func NewVerifier(opts Options) (Verifier, error) {
	switch opts.Kind {
	case "probe":
		return NewProbeVerifier(opts.Probe)
	case "static":
		return StaticVerifier{}, nil
	case "none":
		return NoneVerifier{}, nil
	default:
		return nil, fmt.Errorf("unknown boundary verifier %q (want probe, static or none)", opts.Kind)
	}
}

// Runner is implemented by verifiers that need a background loop.
type Runner interface {
	Run(ctx context.Context)
}
