package storage

import (
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-370: audit_log.actor_id is `uuid NOT NULL`, resource_id and squad_id
// are `uuid`, actor_type is CHECKed against user|agent|system and metadata
// is jsonb. An entry that breaks any of these failed its INSERT, and most
// call sites only log audit failures, so the row was silently lost. On
// the live DB that removed every credentials.access,
// confirmation.standing_match and budget.chat_expired row.
//
// normalizeAuditEntry makes any entry storable without losing what the
// caller meant:
//   - a non-UUID actor id becomes the nil UUID, and the original value is
//     kept as metadata.actor_label;
//   - a non-UUID resource or squad id is cleared and kept as
//     metadata.resource_ref / metadata.squad_ref;
//   - an unknown actor type becomes "system", kept as
//     metadata.actor_type_label;
//   - metadata that is not a JSON object is wrapped as
//     {"original_metadata": "<raw>"} so the extra keys have somewhere to go.
//
// Both stores apply it, so the memory store (unit tests) behaves like
// Postgres. Every rewrite logs a warning naming the action, so the call
// site gets fixed; the rewrite is a safety net, not the contract.

const auditLabelCap = 128

// isCanonicalUUID reports whether s is a 36-char hyphenated UUID, the only
// form the code base writes (uuid.Parse alone also accepts urn: and brace
// forms).
func isCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

func capAuditLabel(s string) string {
	if len(s) <= auditLabelCap {
		return s
	}
	return s[:auditLabelCap]
}

// normalizeAuditEntry returns e unchanged when it is already storable,
// otherwise a rewritten copy (e itself is never modified).
func normalizeAuditEntry(e *domain.AuditEntry) *domain.AuditEntry {
	if e == nil {
		return nil
	}
	extra := map[string]string{}
	out := *e
	changed := false

	switch out.ActorType {
	case "user", "agent", "system":
	default:
		extra["actor_type_label"] = capAuditLabel(out.ActorType)
		out.ActorType = "system"
	}
	if !isCanonicalUUID(out.ActorID) {
		if out.ActorID != "" {
			extra["actor_label"] = capAuditLabel(out.ActorID)
		}
		out.ActorID = uuid.Nil.String()
		changed = true
	}
	if out.ResourceID != "" && !isCanonicalUUID(out.ResourceID) {
		extra["resource_ref"] = capAuditLabel(out.ResourceID)
		out.ResourceID = ""
	}
	if out.SquadID != "" && !isCanonicalUUID(out.SquadID) {
		extra["squad_ref"] = capAuditLabel(out.SquadID)
		out.SquadID = ""
	}

	md, mdRewritten := auditMetadataObject(out.Metadata)
	if len(extra) == 0 && !mdRewritten && !changed {
		return e
	}
	for k, v := range extra {
		if _, taken := md[k]; !taken {
			md[k] = v
		}
	}
	raw, err := json.Marshal(md)
	if err != nil {
		raw = []byte(`{}`)
	}
	out.Metadata = raw

	fields := make([]string, 0, len(extra)+1)
	for k := range extra {
		fields = append(fields, k)
	}
	if mdRewritten {
		fields = append(fields, "original_metadata")
	}
	if changed && len(fields) == 0 {
		fields = append(fields, "empty_actor_id")
	}
	slog.Warn("audit entry normalized to fit audit_log; fix the call site",
		"action", e.Action, "fields", strings.Join(fields, ","))
	return &out
}

// auditMetadataObject decodes metadata as a JSON object. Empty means {}.
// Anything else (invalid JSON, array, scalar) is wrapped so it survives.
func auditMetadataObject(raw json.RawMessage) (map[string]any, bool) {
	md := map[string]any{}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return md, false
	}
	if err := json.Unmarshal(raw, &md); err != nil || md == nil {
		return map[string]any{"original_metadata": capAuditLabel(string(raw))}, true
	}
	return md, false
}
