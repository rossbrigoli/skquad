package httpapi

// ADR-0028 D5 (S-457): the confirmations an agent raised, for its chat.
//
//	GET /api/v1/agents/{agentID}/confirmations
//
// The chat shows a card per confirmation at the end of the thread: the
// options for whoever may decide, the outcome for everyone. The list is
// the agent's confirmations (every resource, exec included) created after
// the chat's reset point, the newest confirmationChatLimit, oldest first.
//
// Anyone who can open the agent's chat may call it. Each row says whether
// the caller may decide it (can_decide; the same authority the decision
// routes check). Rows the caller cannot decide carry the state, the tool
// and the outcome only: no command text (display, exec_argv), args hash or
// deny reason, which were written for the decider.
//
// ETag over the caller and the body they get (the body depends on who
// asks), with If-None-Match → 304. The etag is also in the body, for
// clients behind a proxy that drops response headers.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// confirmationChatLimit is how many of the newest confirmations the chat
// shows.
const confirmationChatLimit = 50

type agentConfirmationView struct {
	ID            string                   `json:"id"`
	ResourceID    string                   `json:"resource_id"`
	ResourceName  string                   `json:"resource_name,omitempty"`
	AgentID       string                   `json:"agent_id"`
	Tool          string                   `json:"tool"`
	State         domain.ConfirmationState `json:"state"`
	CanDecide     bool                     `json:"can_decide"`
	CreatedAt     time.Time                `json:"created_at"`
	DecidedAt     *time.Time               `json:"decided_at,omitempty"`
	DecidedByName string                   `json:"decided_by_name,omitempty"`
	// Who may decide the row: "squad_owner" for a command (exec), or
	// "resource_owner" for a resource (platform admins may decide those
	// too). ApproverName is that owner's display name, for everyone, so a
	// viewer who cannot decide knows who can.
	Approver     string `json:"approver"`
	ApproverName string `json:"approver_name,omitempty"`
	// For deciders only.
	Display      string   `json:"display,omitempty"`
	ExecArgv     []string `json:"exec_argv,omitempty"`
	ArgsHash     string   `json:"args_hash,omitempty"`
	DeniedReason string   `json:"denied_reason,omitempty"`
}

type agentConfirmationsResponse struct {
	AgentID       string                  `json:"agent_id"`
	Confirmations []agentConfirmationView `json:"confirmations"`
	ETag          string                  `json:"etag"`
}

// confirmationDecider answers "may the caller decide this row?" for one
// agent's rows: the exec answer is worked out once, TG-8 answers once
// per resource.
type confirmationDecider struct {
	s         *Server
	caller    *domain.User
	agent     *domain.Agent
	execOwner *bool
	// execOwnerID is the squad owner who decides exec rows ("" when none).
	execOwnerID string
	resources   map[string]*domain.RegistryResource
	allowed     map[string]bool
}

func (d *confirmationDecider) resource(ctx context.Context, id string) (*domain.RegistryResource, error) {
	if r, ok := d.resources[id]; ok {
		return r, nil
	}
	r, err := d.s.store.GetResourceByID(ctx, id)
	if errors.Is(err, storage.ErrNotFound) {
		r, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.resources[id] = r
	return r, nil
}

func (d *confirmationDecider) canDecide(ctx context.Context, resourceID string) (bool, error) {
	if resourceID == storage.SystemExecResourceID {
		if d.execOwner == nil {
			owner, err := d.s.execSquadOwner(ctx, d.agent)
			if err != nil && !errors.Is(err, errExecNoDecider) {
				return false, err
			}
			d.execOwnerID = owner
			yes := err == nil && d.caller != nil && d.caller.ID == owner
			d.execOwner = &yes
		}
		return *d.execOwner, nil
	}
	if ok, done := d.allowed[resourceID]; done {
		return ok, nil
	}
	r, err := d.resource(ctx, resourceID)
	if err != nil {
		return false, err
	}
	ok := r != nil && requireConfirmationAuthority(d.caller, r) == nil
	d.allowed[resourceID] = ok
	return ok, nil
}

// approver says who may decide a row and that owner's user id. Call it
// after canDecide for the same resource, which loads what it reads.
func (d *confirmationDecider) approver(ctx context.Context, resourceID string) (kind, ownerID string) {
	if resourceID == storage.SystemExecResourceID {
		return "squad_owner", d.execOwnerID
	}
	r, err := d.resource(ctx, resourceID)
	if err != nil || r == nil {
		return "resource_owner", ""
	}
	return "resource_owner", r.OwnerUserID
}

func (d *confirmationDecider) resourceName(ctx context.Context, id string) string {
	r, err := d.resource(ctx, id)
	if err != nil || r == nil {
		return ""
	}
	return r.Name
}

// GET /api/v1/agents/{agentID}/confirmations
func (s *Server) listAgentConfirmations(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAccessibleAgent(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	caller := currentUser(ctx)
	filter := storage.ConfirmationFilter{AgentID: agent.ID, Limit: confirmationChatLimit}
	if !agent.ChatResetAt.IsZero() {
		reset := agent.ChatResetAt
		filter.CreatedAfter = &reset
	}
	rows, err := s.store.ListPendingConfirmations(ctx, filter)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	views, err := s.agentConfirmationViews(ctx, caller, agent, rows)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	list, err := json.Marshal(views)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to encode confirmations")
		return
	}
	digest := agentConfirmationsDigest(caller, list)
	w.Header().Set("ETag", `"`+digest+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
	if ifNoneMatchMatches(r.Header.Get("If-None-Match"), digest) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, agentConfirmationsResponse{AgentID: agent.ID, Confirmations: views, ETag: digest})
}

// agentConfirmationViews turns the newest-first rows into the chat's
// oldest-first views for caller.
func (s *Server) agentConfirmationViews(ctx context.Context, caller *domain.User, agent *domain.Agent, rows []*domain.PendingConfirmation) ([]agentConfirmationView, error) {
	d := &confirmationDecider{s: s, caller: caller, agent: agent,
		resources: map[string]*domain.RegistryResource{}, allowed: map[string]bool{}}
	views := make([]agentConfirmationView, len(rows))
	approverIDs := make([]string, len(rows))
	refs := make([]actorRef, 0, 2*len(rows))
	for i, c := range rows {
		can, err := d.canDecide(ctx, c.ResourceID)
		if err != nil {
			return nil, err
		}
		kind, ownerID := d.approver(ctx, c.ResourceID)
		approverIDs[i] = ownerID
		refs = append(refs, actorRef{kind: "user", id: c.DecidedBy}, actorRef{kind: "user", id: ownerID})
		views[i] = agentConfirmationView{
			ID: c.ID, ResourceID: c.ResourceID, ResourceName: d.resourceName(ctx, c.ResourceID),
			AgentID: c.AgentID, Tool: c.Tool, State: c.State, CanDecide: can,
			CreatedAt: c.CreatedAt, DecidedAt: c.DecidedAt, Approver: kind,
		}
	}
	names := s.resolveActorDisplays(ctx, refs)
	out := make([]agentConfirmationView, len(rows))
	for i, c := range rows {
		v := views[i]
		v.DecidedByName = names["user:"+c.DecidedBy]
		v.ApproverName = names["user:"+approverIDs[i]]
		if v.CanDecide {
			v.Display, v.ExecArgv, v.ArgsHash, v.DeniedReason = c.Display, c.ExecArgv, c.ArgsHash, c.DeniedReason
		}
		// Oldest first: the store answers newest first.
		out[len(rows)-1-i] = v
	}
	return out, nil
}

func agentConfirmationsDigest(caller *domain.User, list []byte) string {
	h := sha256.New()
	if caller != nil {
		h.Write([]byte(caller.ID + "|" + string(caller.Role) + "|"))
	}
	h.Write(list)
	return hex.EncodeToString(h.Sum(nil))
}
