package git

// Push-ref gate (S-345, ADR-0019 follow-up).
//
// The git proxy is the only path an agent has to the GitOps repo — the
// write credential lives here, not in the pod. That makes the proxy the
// natural place to enforce WHICH refs a push may move, independent of
// what the git host can or cannot enforce (GitHub free private repos
// offer no branch protection at all).
//
// A git-receive-pack POST body is, in wire order:
//
//	<command-pkt>...  old-sha SP new-sha SP ref [NUL caps] \n
//	<packfile pkts>   (first non-command pkt-line onward)
//	0000              (flush)
//
// The gate reads ONLY the leading command pkts (a few hundred bytes
// per ref), decides, and hands the still-complete body to the
// forwarder — the packfile is never buffered. Because git's
// remote-curl gzip's every POST body (gzip_request=1, see S-329), the
// command section is decompressed from a TEE of the compressed stream:
// the bytes actually consumed are captured and replayed, so upstream
// still receives the original compressed bytes byte-for-byte.
//
// Denial posture: fail-closed. A body that cannot be inspected (bad
// gzip, oversized command section, malformed ref) is refused before
// anything reaches upstream.

import (
	"bytes"
	"compress/gzip"
	"io"
	"strconv"
	"strings"
)

const (
	// pushGateMaxCommands bounds command-section inspection. A push
	// touching more refs than this is pathological (or hostile);
	// refuse rather than parse unbounded.
	pushGateMaxCommands = 4096
	// pushGateMaxCapture bounds the compressed bytes captured while
	// finding the end of the command section (gzip read-ahead is
	// ~32 KiB; several multiples is generous).
	pushGateMaxCapture = 1 << 20
)

// gatePushBody inspects the receive-pack command section of r's body
// against pol and returns the body to forward (byte-identical to the
// original stream) plus the refs the push requested. Denials return a
// drivers.Denied-class error via the reason string.
func gatePushBody(body io.Reader, contentEncoding string, pol *Policy) (io.Reader, []string, string) {
	if body == nil {
		return nil, nil, ""
	}
	capture := &boundedBuf{}
	var plain io.Reader
	if strings.EqualFold(strings.TrimSpace(contentEncoding), "gzip") {
		gz, err := gzip.NewReader(io.TeeReader(body, capture))
		if err != nil {
			return nil, nil, "push_body_uninspectable"
		}
		plain = gz
	} else {
		plain = io.TeeReader(body, capture)
	}

	refs, reason := scanPushCommands(plain)
	if reason != "" {
		return nil, nil, reason
	}
	if capture.over {
		return nil, nil, "push_body_uninspectable"
	}
	for _, ref := range refs {
		if !pol.refAllowed(ref) {
			return nil, nil, "push_ref_denied"
		}
	}
	// Replay: everything the inspector consumed, then the untouched
	// remainder of the original stream.
	return io.MultiReader(bytes.NewReader(capture.Bytes()), body), refs, ""
}

// scanPushCommands reads pkt-lines from the (decompressed) command
// section until the first pkt that is not a push command (i.e. the
// packfile start) or a flush-pkt. Returns the refs seen, or a denial
// reason.
func scanPushCommands(plain io.Reader) ([]string, string) {
	var refs []string
	hdr := make([]byte, pktLineHeaderLen)
	for {
		ref, more, reason := nextPushCommand(plain, hdr)
		if reason != "" {
			return nil, reason
		}
		if !more {
			return refs, ""
		}
		refs = append(refs, ref)
		if len(refs) > pushGateMaxCommands {
			return nil, "push_inspect_limit"
		}
	}
}

// nextPushCommand reads the next ref-update command. more is false at
// the end of the command section; reason is set when the body is
// malformed.
func nextPushCommand(plain io.Reader, hdr []byte) (ref string, more bool, reason string) {
	if _, err := io.ReadFull(plain, hdr); err != nil {
		// EOF/short read before any pack marker: nothing more to
		// gate (an empty or truncated body fails upstream anyway).
		return "", false, ""
	}
	n, perr := strconv.ParseUint(string(hdr), 16, 32)
	if perr != nil || n <= 2 {
		// Not pkt-line / flush: end of command section.
		return "", false, ""
	}
	if n > pktMaxLen {
		return "", false, "push_body_malformed"
	}
	payload := make([]byte, int(n)-pktLineHeaderLen)
	if _, err := io.ReadFull(plain, payload); err != nil {
		return "", false, ""
	}
	ref, ok := parsePushCommand(payload)
	if !ok {
		// First non-command pkt-line: packfile data begins.
		return "", false, ""
	}
	if ref == "" {
		return "", false, "push_body_malformed"
	}
	return ref, true, ""
}

// parsePushCommand extracts the ref from one command pkt-line payload
// shaped "old-sha SP new-sha SP ref [NUL capabilities] [\n]". Returns
// (ref, true) when the payload is a command line; (", ", false) when
// it is pack data; ("", true) when it is a malformed command.
func parsePushCommand(payload []byte) (string, bool) {
	s := string(payload)
	s = strings.TrimSuffix(s, "\n")
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i] // strip NUL-separated capabilities
	}
	// old(40) SP new(40) SP ref
	if len(s) < 40+1+40+1+1 {
		return "", false
	}
	if s[40] != ' ' || s[81] != ' ' {
		return "", false
	}
	old, neu := s[:40], s[41:81]
	if !isHex40(old) || !isHex40(neu) {
		return "", false
	}
	ref := s[82:]
	// Canonical push targets live under refs/ (git itself refuses
	// anything else on receive); anything else is either an attack
	// surface or pack data we misclassified — treat as malformed.
	if !strings.HasPrefix(ref, "refs/") || strings.ContainsAny(ref, " \n") {
		return "", true
	}
	return ref, true
}

func isHex40(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// boundedBuf collects written bytes up to a cap; over marks overflow
// (the gate treats uninspectable-by-cap bodies as denials).
type boundedBuf struct {
	buf   []byte
	over  bool
	limit int
}

func (b *boundedBuf) Write(p []byte) (int, error) {
	if len(b.buf)+len(p) > b.limitN() {
		b.over = true
	} else {
		b.buf = append(b.buf, p...)
	}
	return len(p), nil
}

func (b *boundedBuf) limitN() int {
	if b.limit == 0 {
		return pushGateMaxCapture
	}
	return b.limit
}

func (b *boundedBuf) Bytes() []byte { return b.buf }
