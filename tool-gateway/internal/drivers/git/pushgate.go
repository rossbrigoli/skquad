package git

// Push-ref gate (S-345, ADR-0019 follow-up).
//
// The git proxy is the only path an agent has to the GitOps repo — the
// write credential lives here, not in the pod. That makes the proxy the
// natural place to enforce WHICH refs a push may move, independent of
// what the git host can or cannot enforce (GitHub free private repos
// offer no branch protection at all).
//
// A git-receive-pack POST body is, in wire order
// (gitprotocol-pack "update-requests"):
//
//	shallow <oid>\n ...   (only when pushing from a shallow clone)
//	<command-pkt>...       old-oid SP new-oid SP ref [NUL caps] \n
//	0000                   (flush: end of the command list)
//	[push-option pkts 0000]
//	PACK...                (raw packfile, not pkt-framed)
//
// The gate reads ONLY the leading shallow and command pkts (a few hundred
// bytes per ref), decides, and hands the still-complete body to the
// forwarder: the packfile is never buffered. Because git's
// remote-curl gzip's every POST body (gzip_request=1, see S-329), the
// command section is decompressed from a TEE of the compressed stream:
// the bytes actually consumed are captured and replayed, so upstream
// still receives the original compressed bytes byte-for-byte.
//
// Denial posture: fail-closed (S-421). The command list must end in a
// flush-pkt; anything else before it (a non-command pkt, a delim or
// response-end pkt, a bad length, EOF, a push-cert block, an encoding
// other than none/identity/gzip) is refused, because a list the gate
// cannot read is a list whose refs it cannot check. A flush-only body
// (git's auth probe) carries no commands and moves no refs, so it passes.
// Object ids may be SHA-1 (40 hex) or SHA-256 (64 hex).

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
	switch strings.ToLower(strings.TrimSpace(contentEncoding)) {
	case "gzip":
		gz, err := gzip.NewReader(io.TeeReader(body, capture))
		if err != nil {
			return nil, nil, "push_body_uninspectable"
		}
		plain = gz
	case "", "identity":
		plain = io.TeeReader(body, capture)
	default:
		// deflate, br, stacked encodings...: the gate would read
		// compressed bytes as pkt-lines and find no refs (S-421).
		return nil, nil, "push_body_uninspectable"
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

// scanPushCommands reads the (decompressed) update-requests section:
// optional leading shallow pkts, then ref-update commands up to the
// flush-pkt. Returns the refs seen and, when the section cannot be read,
// a denial reason. It never stops early on an unrecognised pkt (S-421):
// that is a refusal. On a refusal the refs read so far are still
// returned for best-effort callers (the stale-remote renderer); the gate
// itself discards them.
func scanPushCommands(plain io.Reader) ([]string, string) {
	var refs []string
	hdr := make([]byte, pktLineHeaderLen)
	for {
		payload, flush, reason := nextPkt(plain, hdr)
		if reason != "" {
			return refs, reason
		}
		if flush {
			return refs, ""
		}
		if len(refs) == 0 && isShallowLine(payload) {
			// Shallow-clone push: these precede the commands.
			continue
		}
		if bytes.HasPrefix(payload, []byte("push-cert")) {
			// Signed push: the commands sit inside a certificate
			// block. Agents have no signing key; refuse rather than
			// parse a second grammar.
			return refs, "push_cert_unsupported"
		}
		ref, ok := parsePushCommand(payload)
		if !ok || ref == "" {
			return refs, "push_body_malformed"
		}
		refs = append(refs, ref)
		if len(refs) > pushGateMaxCommands {
			return refs, "push_inspect_limit"
		}
	}
}

// nextPkt reads one pkt-line. flush is true for "0000". Any other
// special pkt (0001 delim, 0002 response-end, 0003), a bad header, an
// oversized length or a short read is malformed.
func nextPkt(plain io.Reader, hdr []byte) (payload []byte, flush bool, reason string) {
	if _, err := io.ReadFull(plain, hdr); err != nil {
		return nil, false, "push_body_malformed"
	}
	n, perr := strconv.ParseUint(string(hdr), 16, 32)
	if perr != nil {
		return nil, false, "push_body_malformed"
	}
	if n == 0 {
		return nil, true, ""
	}
	if n <= pktLineHeaderLen {
		return nil, false, "push_body_malformed"
	}
	if n > pktMaxLen {
		return nil, false, "push_body_malformed"
	}
	payload = make([]byte, int(n)-pktLineHeaderLen)
	if _, err := io.ReadFull(plain, payload); err != nil {
		return nil, false, "push_body_malformed"
	}
	return payload, false, ""
}

// isShallowLine reports whether payload is "shallow <oid>[\n]".
func isShallowLine(payload []byte) bool {
	s, ok := strings.CutPrefix(strings.TrimSuffix(string(payload), "\n"), "shallow ")
	return ok && isOID(s)
}

// parsePushCommand extracts the ref from one command pkt-line payload
// shaped "old-oid SP new-oid SP ref [NUL capabilities] [\n]", the two
// ids both SHA-1 (40 hex) or both SHA-256 (64 hex). Returns (ref, true)
// for a command, ("", true) for a command whose ref is unacceptable and
// ("", false) when the payload is not a command at all.
func parsePushCommand(payload []byte) (string, bool) {
	s := string(payload)
	s = strings.TrimSuffix(s, "\n")
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i] // strip NUL-separated capabilities
	}
	old, rest, ok1 := strings.Cut(s, " ")
	neu, ref, ok2 := strings.Cut(rest, " ")
	if !ok1 || !ok2 || len(old) != len(neu) || !isOID(old) || !isOID(neu) {
		return "", false
	}
	// Canonical push targets live under refs/ (git itself refuses
	// anything else on receive); anything else is an attack surface.
	if !strings.HasPrefix(ref, "refs/") || strings.ContainsAny(ref, " \n") {
		return "", true
	}
	return ref, true
}

// isOID reports whether s is a lowercase SHA-1 or SHA-256 object id.
func isOID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && isHex(s)
}

func isHex(s string) bool {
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
