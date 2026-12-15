// ADR-0031 (S-477): the chat event stream.
//
// GET /agents/{agentID}/chat/stream answers text/event-stream: one stream
// per open agent page, covering every turn of that agent. This first
// slice (PR 1) sends pings only, so the whole browser path (Cloudflare,
// Traefik, the web app's /proxy) can be checked before tokens flow; the
// turn events (snapshot, delta, tool, done, ended, gap) arrive with the
// chat stream hub in PR 2.
//
// Off unless SKQUAD_CHAT_STREAMING is true: then the endpoint answers 404
// and the web keeps polling. Last-Event-ID is accepted and ignored (no
// replay; a reconnect gets a snapshot instead).

package httpapi

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
)

// Stream timings and limits (ADR-0031 D1). Vars so tests can shorten them.
var (
	// chatStreamPingInterval keeps proxies from closing an idle stream.
	chatStreamPingInterval = 15 * time.Second
	// chatStreamMaxAge and chatStreamMaxJitter bound a stream's life: the
	// server closes it after 15 minutes plus a random 0-3 minutes, so an
	// expired login cannot keep a stream open and pages do not all
	// reconnect at once.
	chatStreamMaxAge    = 15 * time.Minute
	chatStreamMaxJitter = 3 * time.Minute
	// chatStreamWriteTimeout drops a client that stops reading.
	chatStreamWriteTimeout = 30 * time.Second
)

const (
	// chatStreamMaxPerReplica and chatStreamMaxPerAgentUser are the
	// connection limits; past either the endpoint answers 503 and the
	// page keeps polling.
	chatStreamMaxPerReplica   = 256
	chatStreamMaxPerAgentUser = 4
	// chatStreamRetryMillis is the reconnect delay EventSource uses.
	chatStreamRetryMillis = 3000
	// chatStreamPingFrame keeps proxies from closing an idle stream and
	// tells the page's watchdog the stream is alive.
	chatStreamPingFrame = "event: ping\ndata: {}\n\n"
)

// chatStreamLimiter counts the open streams of one replica.
type chatStreamLimiter struct {
	mu        sync.Mutex
	total     int
	perKey    map[string]int
	maxTotal  int
	maxPerKey int
}

func newChatStreamLimiter(maxTotal, maxPerKey int) *chatStreamLimiter {
	return &chatStreamLimiter{perKey: map[string]int{}, maxTotal: maxTotal, maxPerKey: maxPerKey}
}

// acquire takes a slot for key. It returns "" on success, or the limit
// that refused it ("replica" or "agent_user").
func (l *chatStreamLimiter) acquire(key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.maxTotal {
		return "replica"
	}
	if l.perKey[key] >= l.maxPerKey {
		return "agent_user"
	}
	l.total++
	l.perKey[key]++
	metrics.ChatStreamsOpen.Inc()
	return ""
}

// release gives back a slot acquire took.
func (l *chatStreamLimiter) release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if l.perKey[key] <= 1 {
		delete(l.perKey, key)
	} else {
		l.perKey[key]--
	}
	metrics.ChatStreamsOpen.Dec()
}

// streamAgentChat handles GET /agents/{agentID}/chat/stream.
func (s *Server) streamAgentChat(w http.ResponseWriter, r *http.Request) {
	agentID, userID, ok := s.authorizeChatStream(w, r)
	if !ok {
		return
	}
	key := agentID + "/" + userID
	if reason := s.chatStreams.acquire(key); reason != "" {
		metrics.ChatStreamsRejected.WithLabelValues(reason).Inc()
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, "stream_limit", "too many open chat streams; keep polling")
		return
	}
	defer s.chatStreams.release(key)

	// Subscribe before anything is written: once the client sees the
	// stream open, the hub is already following its turns, so no event
	// can fall between the two. The catch-up frames then bring the page
	// up to date: a snapshot (or a gap) for each turn already running.
	// Last-Event-ID is ignored: there is no replay.
	sub, catchUp := s.chatHub.subscribe(agentID)
	defer s.chatHub.unsubscribe(sub)

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	w.WriteHeader(http.StatusOK)
	if !writeChatStream(w, rc, fmt.Sprintf("retry: %d\n: connected\n\n", chatStreamRetryMillis)) {
		return
	}
	for _, frame := range catchUp {
		if !writeChatStream(w, rc, frame) {
			return
		}
	}
	pumpChatStream(r, w, rc, sub.C)
}

// authorizeChatStream answers the request itself (404, 403, a storage
// error) unless the stream may open. The chat history's visibility rule
// (listAgentChatMessages): agent replies are for the squad owner and
// platform admins only.
func (s *Server) authorizeChatStream(w http.ResponseWriter, r *http.Request) (agentID, userID string, ok bool) {
	if s.cfg == nil || !s.cfg.ChatStreaming {
		writeError(w, http.StatusNotFound, "not_found", "chat streaming is off")
		return "", "", false
	}
	target, ok := s.loadAccessibleAgent(w, r)
	if !ok {
		return "", "", false
	}
	u := currentUser(r.Context())
	squad, err := s.store.GetSquad(r.Context(), target.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return "", "", false
	}
	if squad.OwnerID != u.ID && u.Role != domain.RolePlatformAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "only the squad owner or a platform admin can follow this chat")
		return "", "", false
	}
	return target.ID, u.ID, true
}

// pumpChatStream writes hub frames and pings until the client leaves, a
// write fails, the stream reaches its max age, or the hub drops it.
func pumpChatStream(r *http.Request, w http.ResponseWriter, rc *http.ResponseController, frames <-chan string) {
	ping := time.NewTicker(chatStreamPingInterval)
	defer ping.Stop()
	life := time.NewTimer(chatStreamLifetime())
	defer life.Stop()
	for {
		var chunk string
		select {
		case <-r.Context().Done():
			return
		case <-life.C:
			return
		case frame, open := <-frames:
			// Closed: this stream fell too far behind; the page
			// reconnects and gets a snapshot.
			if !open {
				return
			}
			chunk = frame
		case <-ping.C:
			// A named event, not an SSE comment: EventSource never
			// surfaces comments, and the page's watchdog must see pings.
			chunk = chatStreamPingFrame
		}
		if !writeChatStream(w, rc, chunk) {
			return
		}
	}
}

// chatStreamLifetime is the max age plus a random jitter.
func chatStreamLifetime() time.Duration {
	if chatStreamMaxJitter <= 0 {
		return chatStreamMaxAge
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(chatStreamMaxJitter)))
	if err != nil {
		return chatStreamMaxAge
	}
	return chatStreamMaxAge + time.Duration(n.Int64())
}

// writeChatStream writes one chunk and flushes it. false means the client
// is gone (or stopped reading) and the stream should end.
func writeChatStream(w http.ResponseWriter, rc *http.ResponseController, chunk string) bool {
	// Unsupported only under test recorders; the stream still works.
	_ = rc.SetWriteDeadline(time.Now().Add(chatStreamWriteTimeout))
	if _, err := fmt.Fprint(w, chunk); err != nil {
		return false
	}
	return rc.Flush() == nil
}
