package main

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// startRun runs the canary in the background and returns its bound
// addresses and a stop function that returns run's error.
func startRun(t *testing.T, args []string, getenv func(string) string) ([]net.Addr, func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	readyCh := make(chan []net.Addr, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, args, getenv, io.Discard, func(a []net.Addr) { readyCh <- a })
	}()
	select {
	case addrs := <-readyCh:
		return addrs, func() error {
			cancel()
			select {
			case err := <-errCh:
				return err
			case <-time.After(5 * time.Second):
				t.Fatal("run did not stop on cancel")
				return nil
			}
		}
	case err := <-errCh:
		cancel()
		t.Fatalf("run exited before ready: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("run never became ready")
	}
	return nil, nil
}

// assertAcceptsAndCloses dials addr and expects the connection to be
// accepted and then closed by the canary (EOF on read).
func assertAcceptsAndCloses(t *testing.T, addr string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read from %s: want EOF (canary closes at once), got %v", addr, err)
	}
}

func TestCanaryAcceptsOnEveryAddress(t *testing.T) {
	addrs, stop := startRun(t, []string{"-listen", "127.0.0.1:0, 127.0.0.1:0", "-drain", "0"}, env(nil))
	if len(addrs) != 2 || addrs[0].String() == addrs[1].String() {
		t.Fatalf("want two distinct bound addresses, got %v", addrs)
	}
	for _, a := range addrs {
		for i := 0; i < 3; i++ {
			assertAcceptsAndCloses(t, a.String())
		}
	}
	if err := stop(); err != nil {
		t.Fatalf("clean shutdown returned %v", err)
	}
	// After shutdown nothing listens any more.
	for _, a := range addrs {
		if c, err := net.DialTimeout("tcp", a.String(), time.Second); err == nil {
			_ = c.Close()
			t.Fatalf("%s still accepting after shutdown", a)
		}
	}
}

func TestCanaryListenFromEnv(t *testing.T) {
	addrs, stop := startRun(t, nil, env(map[string]string{"SKQUAD_FENCE_CANARY_LISTEN": "127.0.0.1:0", "SKQUAD_FENCE_CANARY_DRAIN": "0s"}))
	if len(addrs) != 1 {
		t.Fatalf("env listen: got %v", addrs)
	}
	assertAcceptsAndCloses(t, addrs[0].String())
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestCanaryBindFailureIsAnError(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	// The first address binds, the second is taken: run must fail (and
	// release the first).
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := free.Addr().String()
	_ = free.Close()

	err = run(context.Background(), []string{"-listen", freeAddr + "," + busy.Addr().String()}, env(nil), io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "bind "+busy.Addr().String()) {
		t.Fatalf("want bind error for the busy address, got %v", err)
	}
	ln, err := net.Listen("tcp", freeAddr)
	if err != nil {
		t.Fatalf("first listener was not released after the bind failure: %v", err)
	}
	_ = ln.Close()
}

func TestCanaryRejectsBadArguments(t *testing.T) {
	for name, args := range map[string][]string{
		"no port":        {"-listen", "127.0.0.1"},
		"empty entry":    {"-listen", "127.0.0.1:0,"},
		"unknown flag":   {"-port", "80"},
		"stray operand":  {"extra"},
		"bad drain":      {"-listen", "127.0.0.1:0", "-drain", "soon"},
		"negative drain": {"-listen", "127.0.0.1:0", "-drain", "-1s"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := run(context.Background(), args, env(nil), io.Discard, nil); err == nil {
				t.Fatalf("args %q: want error", args)
			}
		})
	}
}

func TestCanaryBadDrainEnvIsAnError(t *testing.T) {
	err := run(context.Background(), []string{"-listen", "127.0.0.1:0"},
		env(map[string]string{"SKQUAD_FENCE_CANARY_DRAIN": "15"}), io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "SKQUAD_FENCE_CANARY_DRAIN") {
		t.Fatalf("want an env drain parse error, got %v", err)
	}
}

// TestCanaryKeepsAcceptingDuringDrain: after the termination signal the
// canary must still accept for the drain period (a dial to a closed port
// is refused, which the gateway probe would count as "blocked"), then
// close its listeners.
func TestCanaryKeepsAcceptingDuringDrain(t *testing.T) {
	const drain = 600 * time.Millisecond
	addrs, stop := startRun(t, []string{"-listen", "127.0.0.1:0", "-drain", drain.String()}, env(nil))
	addr := addrs[0].String()
	stopped := make(chan error, 1)
	start := time.Now()
	go func() { stopped <- stop() }()
	// Well inside the drain window: still accepting.
	time.Sleep(drain / 4)
	select {
	case err := <-stopped:
		t.Fatalf("run returned %v before the drain period elapsed", err)
	default:
	}
	assertAcceptsAndCloses(t, addr)
	if err := <-stopped; err != nil {
		t.Fatalf("clean shutdown returned %v", err)
	}
	if el := time.Since(start); el < drain {
		t.Fatalf("run returned after %s, before the %s drain", el, drain)
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Fatalf("%s still accepting after the drain", addr)
	}
}

func TestParseListenDefault(t *testing.T) {
	got, err := parseListen(defaultListen)
	if err != nil || strings.Join(got, ",") != ":80,:443" {
		t.Fatalf("default listen = %q, %v", got, err)
	}
}
