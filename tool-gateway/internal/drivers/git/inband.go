package git

// In-band answers to a git-receive-pack POST (ADR-0025 D5, generalised
// from the S-342 stale-remote renderer).
//
// A git client cannot show a JSON error body on a push. What it does
// show is the receive-pack report-status ("ng <ref> <message>" becomes
// " ! [remote rejected] <ref> (<message>)") and side-band channel 2,
// which it prints as "remote: ..." lines. So a refused push is answered
// 200 application/x-git-receive-pack-result with:
//
//	[band 2] one pkt per message line          (only with side-band)
//	unpack ng
//	ng <ref> <message>                          (one per command)
//	0000
//
// When the client asked for side-band-64k (or side-band) on its first
// command, git demultiplexes the whole response, so the report-status
// must itself travel inside band 1 followed by a closing flush-pkt, as
// git receive-pack does. Writing it bare makes git fail with a protocol
// error instead of printing the reason.

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// sidebandMaxData is the largest band payload per pkt: git's
	// LARGE_PACKET_MAX (65520) minus the header and the band byte for
	// side-band-64k, 1000 minus the same for the old side-band.
	sidebandMaxData      = 65520 - pktLineHeaderLen - 1
	sidebandSmallMaxData = 1000 - pktLineHeaderLen - 1
	// refusalDrainLimit bounds how much of an unread push body is
	// discarded before answering, so the client sees the answer instead
	// of a reset connection (curl then re-sends a truncated body and git
	// prints a misleading result). It is set at the largest push the
	// common forges accept (2 GiB), well above realistic packs; time is
	// bounded by refusalDrainTimeout.
	refusalDrainLimit = 2 << 30
	// refusalDrainTimeout bounds the drain in time, like Timeout bounds
	// a push that goes upstream.
	refusalDrainTimeout = Timeout
	// unknownRef stands in for the ref list when none could be read.
	unknownRef = "refs/heads/(unknown)"
)

// receivePackRefusal is the in-band body for a refused push: remote
// lines on side-band channel 2 and an "ng" report for every ref. caps is
// the first command's capability list.
func receivePackRefusal(refs []string, caps string, remote []string, ngMsg string) []byte {
	if len(refs) == 0 {
		refs = []string{unknownRef}
	}
	ngMsg = oneLine(ngMsg)
	var report bytes.Buffer
	report.WriteString(pktLine("unpack ng\n"))
	for _, ref := range refs {
		report.WriteString(pktLine("ng " + ref + " " + ngMsg + "\n"))
	}
	report.WriteString("0000")

	maxData := 0
	switch {
	case capsHas(caps, "side-band-64k"):
		maxData = sidebandMaxData
	case capsHas(caps, "side-band"):
		maxData = sidebandSmallMaxData
	default:
		return report.Bytes()
	}
	var out bytes.Buffer
	for _, line := range remote {
		writeBand(&out, 2, []byte(oneLine(line)+"\n"), maxData)
	}
	writeBand(&out, 1, report.Bytes(), maxData)
	out.WriteString("0000")
	return out.Bytes()
}

// writeReceivePackRefusal answers a receive-pack POST in-band. A client
// that did not ask for report-status would read any 200 as success, so
// it gets a 403 whose text git prints instead.
func writeReceivePackRefusal(w http.ResponseWriter, refs []string, caps string, remote []string, ngMsg string) {
	w.Header().Set("Cache-Control", "no-cache")
	if !capsHas(caps, "report-status") && !capsHas(caps, "report-status-v2") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		for _, line := range remote {
			_, _ = io.WriteString(w, oneLine(line)+"\n")
		}
		_, _ = io.WriteString(w, oneLine(ngMsg)+"\n")
		return
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(receivePackRefusal(refs, caps, remote, ngMsg))
}

// writeBand frames data as side-band pkts on channel band.
func writeBand(out *bytes.Buffer, band byte, data []byte, maxData int) {
	for len(data) > 0 {
		n := min(len(data), maxData)
		fmt.Fprintf(out, "%04x", pktLineHeaderLen+1+n)
		out.WriteByte(band)
		out.Write(data[:n])
		data = data[n:]
	}
}

// pktLine frames payload as one pkt-line.
func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", pktLineHeaderLen+len(payload), payload)
}

// capsHas reports whether the space-separated capability list has name.
func capsHas(caps, name string) bool {
	for _, c := range strings.Fields(caps) {
		if c == name {
			return true
		}
	}
	return false
}

// oneLine makes s safe for a single report or side-band line: control
// characters (newlines included) become spaces, and it is capped well
// below the pkt-line limit.
func oneLine(s string) string {
	const maxLine = 1000
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c == 0x7f {
			b[i] = ' '
		}
	}
	if len(b) > maxLine {
		b = append(b[:maxLine-3], "..."...)
	}
	return string(b)
}

// drainBody discards what is left of a refused push body, up to
// refusalDrainLimit and refusalDrainTimeout, so the client is not cut
// off mid-upload. The read deadline is set when w supports it.
func drainBody(w http.ResponseWriter, body io.Reader) {
	if body == nil {
		return
	}
	if w != nil {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(refusalDrainTimeout))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, refusalDrainLimit))
}
