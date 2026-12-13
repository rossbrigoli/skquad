// Command skquad-fence-canary is the dedicated in-cluster target of the
// tool-gateway's boundary probe (S-364 step 1, chart toolGateway.fenceCanary).
//
// It listens on TCP :80 and :443, accepts every connection and closes it
// at once. It serves nothing: the gateway's ProbeVerifier only needs to
// know whether a TCP connect from the gateway pod succeeds (fence absent)
// or is dropped/refused (fence enforced). The pod IP sits inside the pod
// CIDR, so only the toolGateway.clusterCIDRs exclusion of the gateway's
// 0.0.0.0/0:80,443 egress rule can block it.
//
// Ports below 1024 as a non-root user rely on the pod sysctl
// net.ipv4.ip_unprivileged_port_start=0 set by the chart. The process
// exits non-zero if it cannot bind every address, and logs nothing per
// connection.
//
// Drain on SIGTERM/SIGINT: the canary keeps accepting for a drain period
// (default 15s, -drain / SKQUAD_FENCE_CANARY_DRAIN) before it closes its
// listeners. When a pod terminates, the endpoints controller drops it
// from the headless Service at the same time as the kubelet signals it,
// but the gateway can still hold the old pod IP from a cached DNS answer
// for up to the record TTL. A dial to a closed port is refused, and the
// probe counts "refused" as blocked, so without the drain a planned
// termination would read as a (false) blocked result for that window.
// The chart sets terminationGracePeriodSeconds above the drain. A second
// signal exits at once.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Defaults used when neither the flag nor its environment variable is set.
const (
	defaultListen = ":80,:443"
	defaultDrain  = 15 * time.Second
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		cancel() // start the drain
		<-sigs
		log.Printf("fence-canary: second signal, exiting without waiting for the drain")
		os.Exit(0)
	}()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stderr, nil); err != nil {
		log.Printf("fence-canary: %v", err)
		cancel()
		os.Exit(1)
	}
}

// run binds every listen address, then accepts and closes connections
// until ctx is done, keeps accepting for the drain period, and then
// closes the listeners. ready, if non-nil, receives the bound addresses
// once all listeners are up (tests use it to learn ephemeral ports).
func run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer, ready func([]net.Addr)) error {
	addrs, drain, err := parseFlags(args, getenv, stderr)
	if err != nil {
		return err
	}
	lns, err := listenAll(addrs)
	if err != nil {
		return err
	}

	bound := make([]net.Addr, len(lns))
	names := make([]string, len(lns))
	for i, ln := range lns {
		bound[i] = ln.Addr()
		names[i] = ln.Addr().String()
	}
	log.Printf("fence-canary: listening on %s (accept and close)", strings.Join(names, ", "))
	if ready != nil {
		ready(bound)
	}

	var wg sync.WaitGroup
	for _, ln := range lns {
		wg.Add(1)
		go func(ln net.Listener) {
			defer wg.Done()
			acceptLoop(ln)
		}(ln)
	}
	<-ctx.Done()
	if drain > 0 {
		log.Printf("fence-canary: terminating; still accepting for %s so cached DNS answers keep reaching a live canary", drain)
		time.Sleep(drain)
	}
	closeListeners(lns)
	wg.Wait()
	return nil
}

// parseFlags reads the listen addresses and the drain time from the
// flags, which default to the environment.
func parseFlags(args []string, getenv func(string) string, stderr io.Writer) ([]string, time.Duration, error) {
	defListen := strings.TrimSpace(getenv("SKQUAD_FENCE_CANARY_LISTEN"))
	if defListen == "" {
		defListen = defaultListen
	}
	defDrain := defaultDrain
	if v := strings.TrimSpace(getenv("SKQUAD_FENCE_CANARY_DRAIN")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, 0, fmt.Errorf("SKQUAD_FENCE_CANARY_DRAIN: %w", err)
		}
		defDrain = d
	}
	fs := flag.NewFlagSet("skquad-fence-canary", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", defListen, "comma-separated TCP listen addresses (env SKQUAD_FENCE_CANARY_LISTEN)")
	drain := fs.Duration("drain", defDrain, "keep accepting this long after SIGTERM before closing (env SKQUAD_FENCE_CANARY_DRAIN)")
	if err := fs.Parse(args); err != nil {
		return nil, 0, err
	}
	if fs.NArg() > 0 {
		return nil, 0, fmt.Errorf("unexpected arguments: %q", fs.Args())
	}
	if *drain < 0 {
		return nil, 0, fmt.Errorf("drain must not be negative, got %s", *drain)
	}
	addrs, err := parseListen(*listen)
	if err != nil {
		return nil, 0, err
	}
	return addrs, *drain, nil
}

// listenAll binds every address, or none: on a bind failure the ones
// already bound are closed.
func listenAll(addrs []string) ([]net.Listener, error) {
	var lc net.ListenConfig
	lns := make([]net.Listener, 0, len(addrs))
	for _, a := range addrs {
		// Not ctx: the listeners must outlive ctx for the drain.
		ln, err := lc.Listen(context.Background(), "tcp", a)
		if err != nil {
			closeListeners(lns)
			return nil, fmt.Errorf("bind %s: %w", a, err)
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// closeListeners closes every listener.
func closeListeners(lns []net.Listener) {
	for _, ln := range lns {
		_ = ln.Close()
	}
}

// parseListen splits and validates the listen list.
func parseListen(raw string) ([]string, error) {
	var out []string
	for _, a := range strings.Split(raw, ",") {
		a = strings.TrimSpace(a)
		if _, port, err := net.SplitHostPort(a); err != nil || port == "" {
			return nil, fmt.Errorf("listen address must be [host]:port, got %q", a)
		}
		out = append(out, a)
	}
	return out, nil
}

// acceptLoop accepts and immediately closes connections until ln is
// closed. Transient accept errors (e.g. EMFILE) back off briefly; nothing
// is logged per connection or per error.
func acceptLoop(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		_ = c.Close()
	}
}
