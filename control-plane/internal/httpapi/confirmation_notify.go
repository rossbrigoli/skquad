// ADR-0025 D4: what the owner and the agent see about a gated call.
//
//   - display: the optional summary the gateway sends with
//     /confirmation/check, normalised and capped here before it is stored.
//   - the owner's inbox body: agent name, tool, resource and the display,
//     in code spans and a code block so the inbox's markdown renderer
//     shows them as text (no formatting, no links).
//   - the agent message on a decision about a git push (R3), sent through
//     the ordinary user -> agent message path so it wakes a scaled-to-zero
//     agent like any chat message, as a user who may talk to the agent.
package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	// confirmationDisplayMaxBytes caps the stored display (the column
	// CHECK in migration 0079 and the gateway's displayMaxBytes).
	confirmationDisplayMaxBytes = 2048
	// confirmationDisplayTruncated marks a display cut at the cap, so the
	// owner knows part of it is not shown.
	confirmationDisplayTruncated = "\n[truncated]"
	// confirmationToolShownMax bounds the tool name in inbox text (a git
	// push tool carries its matched patterns).
	confirmationToolShownMax = 300
	// confirmationReasonShownMax bounds the owner's deny reason in the
	// agent message.
	confirmationReasonShownMax = 500
	// gitPushToolPrefix marks git push confirmations (ADR-0025 D3); only
	// their decisions are sent to the agent.
	gitPushToolPrefix = "git_push#"
	// gitConfirmationHeader is the retry header the gateway's git route reads.
	gitConfirmationHeader = "X-Skquad-Confirmation-Id"
)

// normalizeConfirmationDisplay replaces every control and format
// character except newline (carriage returns, tabs, escapes, bidi
// overrides, zero-width characters, line and paragraph separators) with
// a visible <U+XXXX> marker, trims trailing space, and caps the result at
// confirmationDisplayMaxBytes on a rune boundary, ending a cut text with
// confirmationDisplayTruncated. Marking instead of deleting keeps a ref
// such as refs/heads/ma<ZWSP>in from showing as refs/heads/main: git
// allows format characters in ref names, and the approval binds the ref
// as pushed, so the owner must see that it differs.
func normalizeConfirmationDisplay(raw string) string {
	raw = strings.ToValidUTF8(raw, "\uFFFD")
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\u2028', r == '\u2029':
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimRightFunc(b.String(), unicode.IsSpace)
	if len(out) <= confirmationDisplayMaxBytes {
		return out
	}
	cut := confirmationDisplayMaxBytes - len(confirmationDisplayTruncated)
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return strings.TrimRightFunc(out[:cut], unicode.IsSpace) + confirmationDisplayTruncated
}

// markdownName renders a name chosen by a user (agent, resource) as an
// inline code span, on one line. Backslash escapes are not enough: the
// inbox renders markdown with GFM, whose autolink literals turn a bare
// URL, www. host or e-mail address in text into a link even when its
// punctuation is escaped, and an agent's name is chosen by the agent's
// owner, who may not be the resource owner reading the inbox. Code spans
// are never autolinked.
func markdownName(s string) string {
	return markdownInlineCode(oneLineText(s))
}

// markdownInlineCode renders s as an inline code span that s cannot end
// early: the fence is one backtick longer than the longest run in s.
func markdownInlineCode(s string) string {
	s = strings.NewReplacer("\n", " ", "\r", " ").Replace(s)
	fence := strings.Repeat("`", longestBacktickRun(s)+1)
	return fence + " " + s + " " + fence
}

// markdownCodeBlock renders text as a fenced code block that the text
// cannot close: the fence is longer than any backtick run in it.
func markdownCodeBlock(text string) string {
	n := longestBacktickRun(text) + 1
	if n < 3 {
		n = 3
	}
	fence := strings.Repeat("`", n)
	return fence + "text\n" + text + "\n" + fence
}

func longestBacktickRun(s string) int {
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	return longest
}

// confirmationAgentLabel is how inbox text names the requesting agent.
func confirmationAgentLabel(agent *domain.Agent, agentID string) string {
	if agent != nil && strings.TrimSpace(agent.Name) != "" {
		return agent.Name
	}
	return agentID
}

// confirmationInboxBody is the owner's action_required body: agent name
// (not only an id or hash), tool and resource, each in a code span, and
// the caller's display in a code block when it sent one. The args hash prefix stays as a
// reference.
func confirmationInboxBody(agentLabel, tool, resourceName, display, argsHash string, created time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Agent %s wants to run %s on resource %s.\n\n",
		markdownName(agentLabel), markdownInlineCode(trimRunes(tool, confirmationToolShownMax)), markdownName(resourceName))
	if display != "" {
		b.WriteString(markdownCodeBlock(display))
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Args %s. Created %s. Actions: deny, approve once (single call, 15-min TTL), approve this and future (standing grant).",
		markdownInlineCode(shortArgsHash(argsHash)), created.Format(time.RFC3339))
	return b.String()
}

// confirmationDecision names an owner decision in the agent message and
// its audit row.
type confirmationDecision struct {
	state     domain.ConfirmationState
	reason    string    // deny only
	expiresAt time.Time // standing only
}

// notifyConfirmationAgent posts the owner's decision on a git push
// confirmation to the requesting agent (ADR-0025 D4.5, R3). Without it
// the agent cannot learn of an approval before the 15-minute TTL runs out.
//
// The message goes through the same path as an owner's chat message
// (from_type user, type consult, pending): the runtime answers user
// messages with the LLM, and syncAgentStatusFromPendingWork flips an idle
// agent to busy, which scales a scaled-to-zero agent up through the
// Agent CR. Best-effort like every other notification: the decision has
// committed and stands if this fails. Other tools are not messaged
// (their callers learn through consume).
//
// The runtime treats a user message as an instruction from that user, so
// the sender must be someone who may talk to the agent, as on the chat
// path (squad owner, platform admin, or a "talk" access grant). The
// decider is only required to own the resource, and with TG-8 grant
// requests that can be another user. Then the message is sent as the
// agent's squad owner and carries only text the control plane wrote:
// no deny reason and no resource name, both chosen by the other user.
// Agent-chosen text (the gateway's display, the repo from the request
// path) is never echoed back as a user turn; the agent already saw the
// held push in its remote: lines.
func (s *Server) notifyConfirmationAgent(ctx context.Context, caller *domain.User, conf *domain.PendingConfirmation, resource *domain.RegistryResource, d confirmationDecision) {
	if conf == nil || caller == nil || !strings.HasPrefix(conf.Tool, gitPushToolPrefix) {
		return
	}
	agent, err := s.store.GetAgent(ctx, conf.AgentID)
	if err != nil {
		slog.Warn("confirmation: agent for decision message unavailable", "confirmation", conf.ID, "error", err)
		return
	}
	senderID, fromDecider, err := s.confirmationMessageSender(ctx, caller, agent)
	if err != nil || senderID == "" {
		slog.Warn("confirmation: no sender for decision message", "confirmation", conf.ID, "agent", agent.ID, "error", err)
		return
	}
	resName := ""
	if fromDecider && resource != nil {
		resName = resource.Name
	}
	text := gitPushDecisionText(conf, resName, d, fromDecider)
	payload, err := json.Marshal(map[string]string{
		"message":               text,
		"confirmation_id":       conf.ID,
		"confirmation_decision": string(d.state),
	})
	if err != nil {
		return
	}
	msg, err := s.store.CreateMessage(ctx, &domain.Message{
		FromType:  "user",
		FromID:    senderID,
		ToAgentID: agent.ID,
		SquadID:   agent.SquadID,
		Type:      domain.MessageConsult,
		Payload:   payload,
		Status:    domain.MessagePending,
	})
	if err != nil {
		slog.Warn("confirmation: decision message failed", "confirmation", conf.ID, "error", err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(ctx, agent.ID); err != nil {
		slog.Warn("confirmation: waking agent for decision message failed", "confirmation", conf.ID, "agent", agent.ID, "error", err)
	}
	sentAs := "decider"
	if !fromDecider {
		sentAs = "squad_owner"
	}
	s.auditConfirmation(ctx, "user", caller.ID, "confirmation.agent_notified", conf.ResourceID, map[string]any{
		"confirmation_id": conf.ID, "agent_id": agent.ID, "tool": truncateAuditField(conf.Tool),
		"decision": string(d.state), "message_id": msg.ID, "sent_as": sentAs, "from_user_id": senderID,
	})
}

// confirmationMessageSender is the user the decision message is sent as:
// the decider when they may talk to the agent (the chat path's
// ensureSquadActionAccess "talk" rule), otherwise the agent's squad
// owner (fromDecider false).
func (s *Server) confirmationMessageSender(ctx context.Context, caller *domain.User, agent *domain.Agent) (string, bool, error) {
	squad, err := s.store.GetSquad(ctx, agent.SquadID)
	if err != nil {
		return "", false, err
	}
	if squad.OwnerID == caller.ID || caller.Role == domain.RolePlatformAdmin {
		return caller.ID, true, nil
	}
	ok, err := s.store.UserMayAccessSquad(ctx, caller.ID, squad.ID, "talk")
	if err != nil {
		return "", false, err
	}
	if ok {
		return caller.ID, true, nil
	}
	return squad.OwnerID, false, nil
}

// gitPushDecisionText is the agent message for a git push decision: the
// decision, the confirmation id and the retry command. The gateway's own
// retry line carries the exact refspecs, which the control plane does
// not have; the message points back to it. fromDecider is false when the
// message is sent as the squad owner for a decider who may not talk to
// the agent: the text then names no one and quotes nothing of theirs.
// resName is shown only when non-empty.
func gitPushDecisionText(conf *domain.PendingConfirmation, resName string, d confirmationDecision, fromDecider bool) string {
	retry := fmt.Sprintf(`git -c http.extraHeader="%s: %s" push origin <the same refspecs and -o options as the held push>`, gitConfirmationHeader, conf.ID)
	who := "The owner"
	if !fromDecider {
		who = "The resource's owner (another user, relayed by the platform)"
	}
	on := ""
	if resName != "" {
		on = fmt.Sprintf(" (resource %q)", oneLineText(trimRunes(resName, confirmationToolShownMax)))
	}
	var b strings.Builder
	switch d.state {
	case domain.ConfirmationApprovedOnce:
		fmt.Fprintf(&b, "%s approved git push confirmation %s once%s.\n", who, conf.ID, on)
		b.WriteString("Retry the same push within 15 minutes; the approval releases exactly the commands it was asked for, once:\n")
		b.WriteString("  " + retry + "\n")
		b.WriteString("The held push printed this command with the refspecs filled in (remote: lines). A different push needs a new approval.")
	case domain.ConfirmationApprovedStanding:
		fmt.Fprintf(&b, "%s approved git push confirmation %s and future pushes to the same repository that match the same protected ref patterns until %s%s.\n",
			who, conf.ID, d.expiresAt.UTC().Format(time.RFC3339), on)
		b.WriteString("Retry the push:\n")
		b.WriteString("  " + retry + "\n")
		b.WriteString("The held push printed this command with the refspecs filled in (remote: lines). Later pushes that match the same patterns pass without the header.")
	case domain.ConfirmationDenied:
		fmt.Fprintf(&b, "%s denied git push confirmation %s%s.", who, conf.ID, on)
		if fromDecider {
			fmt.Fprintf(&b, " Reason: %q", oneLineText(trimRunes(d.reason, confirmationReasonShownMax)))
		}
		b.WriteString("\nNothing was pushed. Do not retry this push with this confirmation id; change the push or ask the owner.")
	}
	return b.String()
}

// oneLineText replaces control characters (newlines included) with
// spaces.
func oneLineText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}
