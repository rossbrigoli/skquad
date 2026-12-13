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
//	[push-option pkts 0000] (only when a command's caps hold push-options)
//	PACK...                (raw packfile, not pkt-framed)
//
// The gate reads ONLY the leading shallow and command pkts (a few hundred
// bytes per ref), plus the push options when an approval gate applies,
// decides, and hands the still-complete body to the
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
	// pushGateMaxOptions bounds the push options read (git sends one
	// pkt per -o).
	pushGateMaxOptions = 256
	// pushGateMaxCapture bounds the compressed bytes captured while
	// finding the end of the command section (gzip read-ahead is
	// ~32 KiB; several multiples is generous).
	pushGateMaxCapture = 1 << 20
)

// gatePushBody inspects the receive-pack command section of r's body
// against pol and returns the body to forward (byte-identical to the
// original stream) plus the refs the push requested (the refs view of
// gatePushCommands). Denials return a
// drivers.Denied-class error via the reason string.
func gatePushBody(body io.Reader, contentEncoding string, pol *Policy) (io.Reader, []string, string) {
	gated, cmds, reason := gatePushCommands(body, contentEncoding, pol)
	if gated == nil {
		return nil, nil, reason
	}
	return gated, commandRefs(cmds), reason
}

// gatePushCommands is gatePushBody returning the parsed commands (ref,
// old and new ids, capabilities) instead of the bare refs, for the
// push_refs_confirm gate (ADR-0025 D3). It reads up to the command
// flush and no further: the push-option section, when there is one, is
// read only by a gate that needs it (pushStream.readOptions), so a push
// no approval applies to is forwarded exactly as before. The returned
// pushStream is the body to forward; it is nil when body is nil or on a
// refusal.
func gatePushCommands(body io.Reader, contentEncoding string, pol *Policy) (*pushStream, []pushCommand, string) {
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

	cmds, reason := scanPushCommandList(plain)
	if reason != "" {
		return nil, nil, reason
	}
	if capture.over {
		return nil, nil, "push_body_uninspectable"
	}
	for _, c := range cmds {
		if !pol.refAllowed(c.Ref) {
			return nil, nil, "push_ref_denied"
		}
	}
	return &pushStream{orig: body, plain: plain, capture: capture}, cmds, ""
}

// pushStream is a receive-pack POST body whose command section has been
// read. Reading it yields everything the inspector consumed, then the
// untouched remainder of the original stream, so upstream receives the
// original bytes. The replay starts at the first Read: anything
// readOptions consumes before that is replayed too.
type pushStream struct {
	orig    io.Reader // the original (possibly compressed) stream
	plain   io.Reader // decompressed view, positioned after the command flush
	capture *boundedBuf
	fwd     io.Reader // the replay, once the first Read started it
}

func (b *pushStream) Read(p []byte) (int, error) {
	if b.fwd == nil {
		b.fwd = io.MultiReader(bytes.NewReader(b.capture.Bytes()), b.orig)
	}
	return b.fwd.Read(p)
}

// announcesPushOptions reports whether any command's capability list
// names push-options. git receive-pack parses the feature list on every
// command line, not only the first, and then reads an option section
// after the command flush, so every line counts here too. The test is a
// substring match, wider than receive-pack's: reading for options that
// are not there fails closed (the pack does not parse as pkt-lines),
// while missing options that are there would let them past the gate.
func announcesPushOptions(cmds []pushCommand) bool {
	for _, c := range cmds {
		if strings.Contains(c.Caps, "push-options") {
			return true
		}
	}
	return false
}

// readOptions reads the push-option section that follows the command
// flush when cmds announce push-options (nil otherwise): one pkt per
// option up to a flush-pkt, under the same fail-closed rules as the
// command list and within the same capture bound. Only a gated push
// calls it, so its limits never refuse a push no approval applies to.
// It must run before the body is first read.
func (b *pushStream) readOptions(cmds []pushCommand) ([]string, string) {
	if !announcesPushOptions(cmds) {
		return nil, ""
	}
	if b.fwd != nil {
		return nil, "push_body_uninspectable"
	}
	options, reason := scanPushOptions(b.plain)
	if reason != "" {
		return nil, reason
	}
	if b.capture.over {
		return nil, "push_body_uninspectable"
	}
	return options, ""
}

// scanPushOptions reads the push-option section: one pkt per option up
// to a flush-pkt. An empty pkt ("0004") is an empty option, as for git's
// packet reader (git push -o ""). Anything else is malformed, as in the
// command list.
func scanPushOptions(plain io.Reader) ([]string, string) {
	var options []string
	hdr := make([]byte, pktLineHeaderLen)
	for {
		payload, flush, reason := nextPkt(plain, hdr)
		if reason != "" {
			return nil, reason
		}
		if flush {
			return options, ""
		}
		options = append(options, strings.TrimSuffix(string(payload), "\n"))
		if len(options) > pushGateMaxOptions {
			return nil, "push_inspect_limit"
		}
	}
}

// pushCommand is one parsed ref-update command. Caps holds the
// capability list sent after the command's NUL; git sends one on the
// first command only, but receive-pack reads one on any (pushCaps).
type pushCommand struct {
	Ref, Old, New string
	Caps          string
}

// pushCaps is the capability lists of all commands, joined: what
// receive-pack acts on, since it reads a list on every command line.
func pushCaps(cmds []pushCommand) string {
	var parts []string
	for _, c := range cmds {
		if c.Caps != "" {
			parts = append(parts, c.Caps)
		}
	}
	return strings.Join(parts, " ")
}

// commandRefs is the refs of cmds, in push order; nil when there are none.
func commandRefs(cmds []pushCommand) []string {
	if len(cmds) == 0 {
		return nil
	}
	refs := make([]string, 0, len(cmds))
	for _, c := range cmds {
		refs = append(refs, c.Ref)
	}
	return refs
}

// scanPushCommandList reads the (decompressed) update-requests section:
// optional leading shallow pkts, then ref-update commands up to the
// flush-pkt. Returns the commands seen and, when the section cannot be
// read, a denial reason. It never stops early on an unrecognised pkt
// (S-421): that is a refusal. On a refusal the commands read so far are
// still returned for best-effort callers (the stale-remote renderer);
// the gate itself discards them.
func scanPushCommandList(plain io.Reader) ([]pushCommand, string) {
	var cmds []pushCommand
	hdr := make([]byte, pktLineHeaderLen)
	for {
		payload, flush, reason := nextPkt(plain, hdr)
		if reason != "" {
			return cmds, reason
		}
		if flush {
			return cmds, ""
		}
		if len(cmds) == 0 && isShallowLine(payload) {
			// Shallow-clone push: these precede the commands.
			continue
		}
		if bytes.HasPrefix(payload, []byte("push-cert")) {
			// Signed push: the commands sit inside a certificate
			// block. Agents have no signing key; refuse rather than
			// parse a second grammar.
			return cmds, "push_cert_unsupported"
		}
		cmd, ok := parsePushCommand(payload)
		if !ok || cmd.Ref == "" {
			return cmds, "push_body_malformed"
		}
		cmds = append(cmds, cmd)
		if len(cmds) > pushGateMaxCommands {
			return cmds, "push_inspect_limit"
		}
	}
}

// nextPkt reads one pkt-line. flush is true for "0000"; "0004" is an
// empty payload (no command parses from it, but it is a valid empty
// push option). Any other special pkt (0001 delim, 0002 response-end,
// 0003), a bad header, an oversized length or a short read is
// malformed.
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
	if n < pktLineHeaderLen {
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

// parsePushCommand parses one command pkt-line payload shaped
// "old-oid SP new-oid SP ref [NUL capabilities] [\n]", the two ids both
// SHA-1 (40 hex) or both SHA-256 (64 hex). Returns (cmd, true) for a
// command, a command with an empty Ref and true for a command whose ref
// is unacceptable, and false when the payload is not a command at all.
func parsePushCommand(payload []byte) (pushCommand, bool) {
	s := string(payload)
	s = strings.TrimSuffix(s, "\n")
	caps := ""
	if i := strings.IndexByte(s, 0); i >= 0 {
		s, caps = s[:i], s[i+1:] // NUL-separated capabilities
	}
	old, rest, ok1 := strings.Cut(s, " ")
	neu, ref, ok2 := strings.Cut(rest, " ")
	if !ok1 || !ok2 || len(old) != len(neu) || !isOID(old) || !isOID(neu) {
		return pushCommand{}, false
	}
	// Canonical push targets live under refs/ (git itself refuses
	// anything else on receive); anything else is an attack surface.
	if !strings.HasPrefix(ref, "refs/") || strings.ContainsAny(ref, " \n") {
		return pushCommand{}, true
	}
	return pushCommand{Ref: ref, Old: old, New: neu, Caps: caps}, true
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
