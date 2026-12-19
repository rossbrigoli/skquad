// TG-2 (S-248): governed egress plane — internal policy API and shared
// validation helpers for the typed registry.
package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/skquad-ai/skquad/control-plane/internal/domain"
	"github.com/skquad-ai/skquad/control-plane/internal/egresspolicy"
)

// writeViolations renders a structured 400 for validation failures. The
// shape is stable for API clients:
//
//	{"error":{"code":"...","message":"..."},"violations":[{field,code,message}]}
func writeViolations(w http.ResponseWriter, code string, message string, violations egresspolicy.Violations) {
	writeViolationsStatus(w, http.StatusBadRequest, code, message, violations)
}

// writeViolationsStatus is writeViolations with another status, for a
// stored document that fails validation now (409, S-391).
func writeViolationsStatus(w http.ResponseWriter, status int, code string, message string, violations egresspolicy.Violations) {
	if violations == nil {
		violations = egresspolicy.Violations{}
	}
	writeJSON(w, status, map[string]any{
		"error":      map[string]string{"code": code, "message": message},
		"violations": violations,
	})
}

// validateTypedResourceFields validates the TG-2 typed fields for a
// resource create/update. It returns violations for the first failing
// area (ceiling first, then config) so callers get a deterministic order.
func validateTypedResourceFields(resourceType string, endpointConfig, policyCeiling json.RawMessage, riskTier, egressClass string) egresspolicy.Violations {
	if v := validateTierAndClass(riskTier, egressClass); len(v) > 0 {
		return v
	}
	if !egresspolicy.IsTyped(resourceType) {
		// Untyped resources must not smuggle typed config in: an empty
		// object is fine (default), anything else is rejected so a
		// mis-set type can never create half-typed resources.
		if !isEmptyJSONObject(endpointConfig) {
			return egresspolicy.Violations{{Field: "endpoint_config", Code: "not_typed", Message: "endpoint_config is only valid for web/rest/mcp/git resources"}}
		}
		if !isEmptyJSONObject(policyCeiling) {
			return egresspolicy.Violations{{Field: "policy_ceiling", Code: "not_typed", Message: "policy_ceiling is only valid for web/rest/mcp/git resources"}}
		}
		return nil
	}
	if resourceType == "mcp" && egresspolicy.IsBrowserConfig(endpointConfig) {
		// TG-6 slice D: browser-driver mcp resources fold the flat
		// browser ceiling (docs/tg6-browser-protocol.md §2/§6), not the
		// plain-mcp ceiling, and must be internal-class: the browser
		// service is an in-cluster endpoint and registration enumerates
		// it through the gateway's private-egress path.
		if !strings.EqualFold(strings.TrimSpace(egressClass), "internal") {
			return egresspolicy.Violations{{Field: "egress_class", Code: "invalid_value", Message: "browser resources must use egress_class=internal (in-cluster browser service)"}}
		}
		if v := egresspolicy.ValidateBrowserCeiling(policyCeiling); len(v) > 0 {
			return v
		}
		return egresspolicy.ValidateEndpointConfig(resourceType, endpointConfig)
	}
	if v := egresspolicy.ValidateCeiling(resourceType, policyCeiling); len(v) > 0 {
		return v
	}
	return egresspolicy.ValidateEndpointConfig(resourceType, endpointConfig)
}

func validateTierAndClass(riskTier, egressClass string) egresspolicy.Violations {
	var v egresspolicy.Violations
	if riskTier != "" && riskTier != "low" && riskTier != "medium" && riskTier != "high" {
		v = append(v, egresspolicy.Violation{Field: "risk_tier", Code: "invalid_value", Message: "risk_tier must be low, medium or high"})
	}
	if egressClass != "" && egressClass != "public" && egressClass != "internal" {
		v = append(v, egresspolicy.Violation{Field: "egress_class", Code: "invalid_value", Message: "egress_class must be public or internal"})
	}
	return v
}

func isEmptyJSONObject(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null" || string(raw) == "{}"
}

// ── Internal policy API (design §5.1.5, TG-2) ─────────────────────────────
//
// GET /internal/v1/policy?agent=<id>
//
// The gateway's single source of truth for agent policy. Contract (TG-1):
//   - 200: {agent_id, credential_hash, generation, grants:[...]} + ETag
//   - 304 on If-None-Match match
//   - 404 unknown agent
//   - empty credential_hash authorizes nothing (gateway must deny)
//   - response agent_id must match the requested agent
//
// SECURITY: this endpoint must never leak secret material. credential_hash
// is base64 RawStd sha256 of the agent token (same encoding as
// matchesAgentCredential). Endpoint configs, ceilings, constraints and
// tools snapshots are emitted as denylist-stripped copies
// (stripWithShape) as defense-in-depth — they are schema-validated to
// never contain secrets, but a future schema slip must not become an
// exfil path. Keys that are NAMES rather than fields (mcp per_tool tool
// names, ssh ceiling host_groups group names, JSON Schema parameter
// names) are exempt as keys; under a secret-looking name only the
// structure a reader needs survives (S-386, see nameMap).
//
// Caller posture (S-359, ADR-0021): the route is served only on the
// internal listener (:8081) behind requireWorkloadRole(gateway): the
// caller's projected ServiceAccount token is checked with a TokenReview
// before this handler runs, so a 304 is never served to another caller.
// Do not expose this route outside the cluster.

// policyGrant is one effective grant in the policy snapshot.
type policyGrant struct {
	ResourceID   string          `json:"resource_id"`
	ResourceType string          `json:"resource_type"`
	Config       json.RawMessage `json:"config,omitempty"`
	Constraints  json.RawMessage `json:"constraints,omitempty"`
	Ceiling      json.RawMessage `json:"ceiling,omitempty"`
	RiskTier     string          `json:"risk_tier,omitempty"`
	EgressClass  string          `json:"egress_class,omitempty"`
	// TG-5 slice B2a: MCP tool snapshot surfaced for the gateway's mcp
	// driver (tools + gateway-canonical hash, docs §6.3). The ceiling is
	// emitted verbatim (tools_allow/tools_deny/per_tool/rate_per_min/
	// max_args_bytes) exactly as the slice A driver folds it; per_tool
	// keys are tool names and survive the secret strip (S-386). Snapshot
	// input schemas pass through the same secret-stripping defense as
	// configs, schema-aware: parameter and definition names (keys of
	// properties, $defs, ...) are kept, while secret-looking keys at
	// every other position (keywords, vendor extensions, keys inside
	// data values such as default or examples) are removed. Data VALUES
	// are kept, except under a secret-looking parameter or definition
	// name, where every string or number outside the schema's structure
	// (type, format, $ref, required, numeric bounds) is redacted. The
	// gateway does not read the snapshot today. The stripped copy can
	// differ from the bytes ToolsHash covers.
	ToolsSnapshot json.RawMessage `json:"tools_snapshot,omitempty"`
	ToolsHash     string          `json:"tools_hash,omitempty"`
}

// policySnapshot is the full policy document for one agent.
type policySnapshot struct {
	AgentID        string        `json:"agent_id"`
	CredentialHash string        `json:"credential_hash"`
	Generation     int           `json:"generation"`
	Grants         []policyGrant `json:"grants"`
	// GitGatedRepos (ADR-0025 D2) lists the push approval gates of every
	// live git resource, granted to this agent or not, so the gateway
	// holds a push to a gated repo even through an ungated resource for
	// the same repo. Omitted when empty (and for an agent with no live git
	// grant, which never reaches the git driver). Read by the gateway as
	// tool-gateway/internal/policy.Snapshot.GitGatedRepos.
	GitGatedRepos []gitGatedRepo `json:"git_gated_repos,omitempty"`
	// SquadNamespace (ADR-0030) is the agent's squad namespace, where the
	// operator runs its per-agent browser pod when browsers live in squad
	// namespaces. The gateway builds the pod's host name from it and
	// refuses the call when it is missing or not a DNS label. Read as
	// tool-gateway/internal/policy.Snapshot.SquadNamespace.
	SquadNamespace string `json:"squad_namespace,omitempty"`
}

// squadWorkloadNamespace is the namespace the operator reconciles for a
// squad: spec.namespace, written verbatim from squad.Namespace, else
// squad-<id>. It must equal the operator's SquadNamespace; both sides pin
// the same cases (TestSquadWorkloadNamespaceFollowsOperator here,
// TestSquadNamespaceMatchesControlPlane in the operator).
func squadWorkloadNamespace(squad *domain.Squad) string {
	if squad.Namespace != "" {
		return squad.Namespace
	}
	return "squad-" + squad.ID
}

// gitGatedRepo is one git_gated_repos entry: a git resource's base_url
// (credentials, query and fragment removed), its ceiling repos_allow
// (globs relative to base_url) and its ceiling push_refs_confirm. No
// resource name or id: the gateway only places the gate by (host, repo).
// The shape is the gateway's gatedRepoShape
// (tool-gateway/internal/drivers/git/confirmgate.go).
type gitGatedRepo struct {
	BaseURL         string          `json:"base_url"`
	Repos           json.RawMessage `json:"repos"`
	PushRefsConfirm json.RawMessage `json:"push_refs_confirm"`
}

// secretKeyDenylist: any JSON key matching one of these substrings is
// stripped from policy responses, at any depth, unless the key sits at
// a NAME position (see stripShape). Matching is case-insensitive and
// ignores '-' and '_', so api_key, apiKey, api-key and x-api-key all
// match "apikey". The schema already forbids secrets in
// endpoint_config; this is the belt to the suspenders.
var secretKeyDenylist = []string{
	"secret", "password", "passwd", "token", "apikey",
	"credential", "authorization", "authref", "privatekey", "accesskey",
}

var secretKeySeparators = strings.NewReplacer("-", "", "_", "")

// redactedNameValue replaces data under a secret-looking NAME key (e.g.
// per_tool: {"api_key": "sk-..."}), so the raw value never leaves the
// control plane. Where the reader expects a rule object or a boolean
// flag, the marker reaches the gateway as a malformed rule, which the
// confirmation gate and the mcp driver both treat fail-closed.
const redactedNameValue = "[redacted]"

func isSecretKey(key string) bool {
	k := secretKeySeparators.Replace(strings.ToLower(key))
	for _, bad := range secretKeyDenylist {
		if strings.Contains(k, bad) {
			return true
		}
	}
	return false
}

// stripShape describes where name-keyed maps sit in one kind of
// document (S-386). Most keys in these documents are fixed field names
// and are stripped when they look like secret material. A few maps are
// keyed by NAMES chosen by a user or an upstream server instead: MCP
// per_tool rules keyed by tool name (rotate_token, get_credentials),
// SSH host_groups keyed by group name, and JSON Schema properties
// keyed by parameter name. Stripping those keys dropped the rule or
// parameter itself — for per_tool, the owner-confirmation gate never
// saw the rule and the call ran unapproved.
//
// A nil *stripShape is the generic shape: every key at every depth is
// checked against the denylist (the pre-S-386 behaviour). Name
// exemption is positional, never by key text: only the keys listed in
// nameMaps of the shape that applies to the current object are name
// maps, so a "per_tool" or "properties" key anywhere else gets no
// exemption.
type stripShape struct {
	// nameMaps: keys of this object whose value is a map keyed by
	// names.
	nameMaps map[string]*nameMap
	// fields: keys of this object whose value has a known shape. The
	// key itself is still checked against the denylist.
	fields map[string]*stripShape
	// items: shape of the elements when the value is an array.
	items *stripShape
	// structural: keys of this object whose scalar value (or the scalar
	// elements of an array value) is structure a reader needs, kept
	// even inside an entry under a secret-looking name (see sealed in
	// stripValue). Nested objects under these keys stay sealed.
	structural map[string]bool
}

// nameMap is the grammar of one name-keyed map.
//
// A name that does not look secret is handled exactly as before S-386:
// its key is kept and its value walked (with entry for an object).
//
// A secret-looking name is the case S-386 opens up, so it is kept only
// under strict rules, and everything under it is SEALED (see
// stripValue): strings and numbers become redactedNameValue unless the
// shape marks the position as structural. So the output under a
// secret-looking name is never more than the structure the readers
// need; secret data that used to be dropped together with the name key
// stays out.
//   - The name must match the name grammar. If it does not (e.g. secret
//     text smuggled into the key itself), the entry is dropped as
//     before, or, when badNameRedactsMap is set, the whole map becomes
//     redactedNameValue so the reader fails closed rather than missing a
//     rule.
//   - Its value must be an accepted entry kind; anything else (other
//     than null) becomes redactedNameValue.
type nameMap struct {
	// entry: shape of an entry that is an object (nil: generic).
	entry *stripShape
	// Accepted entry kinds under a secret-looking name.
	objectEntries   bool
	boolEntries     bool // JSON Schema boolean schemas
	nameListEntries bool // arrays of property names (dependentRequired, dependencies)
	// name: grammar a secret-looking name must match to be kept.
	name *regexp.Regexp
	// badNameRedactsMap: a secret-looking name outside the grammar
	// replaces the whole map with redactedNameValue (fail closed)
	// instead of dropping that one entry.
	badNameRedactsMap bool
}

// stripWithShape is the single secret stripper. Keys at field positions
// are dropped when they look secret; keys at name positions follow the
// nameMap rules.
func stripWithShape(v any, shape *stripShape) any {
	return stripValue(v, shape, false)
}

// stripValue walks v. sealed is set inside an entry under a
// secret-looking name: there, string and number leaves are replaced by
// redactedNameValue except at structural positions, while objects,
// arrays, booleans and null keep their shape (a confirmation flag is a
// boolean, so the gate still sees it; a non-boolean flag becomes the
// marker and the gate fails closed).
func stripValue(v any, shape *stripShape, sealed bool) any {
	switch t := v.(type) {
	case map[string]any:
		return stripObject(t, shape, sealed)
	case []any:
		var elem *stripShape
		if shape != nil {
			elem = shape.items
		}
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = stripValue(val, elem, sealed)
		}
		return out
	case bool, nil:
		return v
	default:
		if sealed {
			return redactedNameValue
		}
		return v
	}
}

// stripObject drops secret keys and strips each remaining field by its
// shape.
func stripObject(obj map[string]any, shape *stripShape, sealed bool) map[string]any {
	out := make(map[string]any, len(obj))
	for k, val := range obj {
		if !isSecretKey(k) {
			out[k] = stripField(k, val, shape, sealed)
		}
	}
	return out
}

func stripField(k string, val any, shape *stripShape, sealed bool) any {
	if shape == nil {
		return stripValue(val, nil, sealed)
	}
	if nm, ok := shape.nameMaps[k]; ok {
		return stripNameMap(val, nm, sealed)
	}
	if sealed && shape.structural[k] {
		return keepStructuralLeaves(val)
	}
	return stripValue(val, shape.fields[k], sealed)
}

// keepStructuralLeaves keeps a structural scalar, or the scalar
// elements of a structural array, as they are. Anything nested deeper
// is not structure and stays sealed.
func keepStructuralLeaves(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return stripValue(t, nil, true)
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			switch val.(type) {
			case map[string]any, []any:
				out[i] = stripValue(val, nil, true)
			default:
				out[i] = val
			}
		}
		return out
	default:
		return v
	}
}

// stripNameMap walks a name-keyed map. A value that is not an object
// does not match the grammar and gets the generic strip.
func stripNameMap(v any, nm *nameMap, sealed bool) any {
	names, ok := v.(map[string]any)
	if !ok {
		return stripValue(v, nil, sealed)
	}
	out := make(map[string]any, len(names))
	for name, val := range names {
		if !isSecretKey(name) {
			out[name] = stripNameEntry(val, nm, sealed)
			continue
		}
		if nm.name != nil && !nm.name.MatchString(name) {
			if nm.badNameRedactsMap {
				return redactedNameValue
			}
			continue
		}
		if val == nil {
			out[name] = nil
			continue
		}
		if !nm.accepts(val) {
			out[name] = redactedNameValue
			continue
		}
		out[name] = stripNameEntry(val, nm, true)
	}
	return out
}

// accepts reports whether val is an entry kind the grammar allows.
func (nm *nameMap) accepts(val any) bool {
	switch t := val.(type) {
	case map[string]any:
		return nm.objectEntries
	case bool:
		return nm.boolEntries
	case []any:
		if !nm.nameListEntries {
			return false
		}
		for _, e := range t {
			if _, ok := e.(string); !ok {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// stripNameEntry walks one entry of a name map.
func stripNameEntry(val any, nm *nameMap, sealed bool) any {
	switch t := val.(type) {
	case map[string]any:
		return stripValue(t, nm.entry, sealed)
	case []any:
		if nm.nameListEntries {
			// Property names: strings are names, kept.
			return keepStructuralLeaves(t)
		}
	}
	return stripValue(val, nil, sealed)
}

var (
	// mcpNameGrammar: MCP tool names (spec: 1..128 of A-Z a-z 0-9 _ - .),
	// also used for JSON Schema parameter and definition names. A
	// secret-looking name with any other character (e.g. "token=sk-...")
	// gets no exemption.
	mcpNameGrammar = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	// sshHostGroupNameGrammar mirrors egresspolicy validateHostGroup
	// (validate.go hostGroupNameRe).
	sshHostGroupNameGrammar = regexp.MustCompile(`^[a-z0-9_-]+$`)
)

// Shapes of the documents the policy snapshot and the runtime resource
// view emit (S-386). Only the canonical typed resource types that
// declare a name-keyed map that a reader uses get one; every other type
// (untyped, the legacy "api" alias, unknown) and every other layer keeps
// the generic full strip.
var (
	// mcp ceiling and grant constraints: per_tool is keyed by tool
	// name (egresspolicy validate.go per_tool, subset.go
	// validateMCPPerToolEntry; gateway mcp/policy.go perToolRule and
	// policy/confirmation.go; runtime synthetic_tools.py). An entry is
	// an object of boolean confirmation flags, so under a secret-looking
	// name nothing but booleans survives. A secret-looking tool name
	// outside the MCP grammar redacts the whole per_tool map: dropping
	// the one entry would silently un-gate that tool.
	mcpPolicyLayerShape = &stripShape{nameMaps: map[string]*nameMap{"per_tool": {
		objectEntries:     true,
		name:              mcpNameGrammar,
		badNameRedactsMap: true,
	}}}
	// ssh ceiling only: host_groups is keyed by admin-chosen group name
	// (egresspolicy validateHostGroups; gateway ssh/apply.go
	// applyCeiling.HostGroups reads hosts and tier). Grant constraints
	// carry host_groups_allow, never host_groups, so ssh constraints get
	// the generic strip. Dropping a group is fail-closed (an apply to an
	// unknown group is denied), so a bad name just drops its entry.
	sshCeilingShape = &stripShape{nameMaps: map[string]*nameMap{"host_groups": {
		entry:         &stripShape{structural: map[string]bool{"hosts": true, "tier": true}},
		objectEntries: true,
		name:          sshHostGroupNameGrammar,
	}}}
	// mcp tools_snapshot: [{name, description, inputSchema}], where
	// inputSchema is JSON Schema from the upstream MCP server.
	mcpToolsSnapshotShape = newMCPToolsSnapshotShape()
)

// newMCPToolsSnapshotShape builds the recursive JSON Schema grammar.
// Name maps (keyed by property name, pattern, or definition name):
// properties, patternProperties, $defs, definitions, dependentSchemas,
// dependentRequired, dependencies. Subschema positions: everything a
// schema keyword can hold a schema in. Keyword VALUES that are data
// (default, examples, const, enum) and vendor extensions (x-*) keep the
// generic strip; under a secret-looking parameter or definition name
// they are sealed, so only the schema's structure (type, format, $ref,
// required, numeric bounds) survives there.
func newMCPToolsSnapshotShape() *stripShape {
	schema := &stripShape{}
	// A list of schemas (allOf, prefixItems, ...).
	schemaList := &stripShape{items: schema}
	// A schema, or a list of schemas (draft-04 tuple "items").
	schemaOrList := &stripShape{items: schema}
	schemaNames := &nameMap{entry: schema, objectEntries: true, boolEntries: true, name: mcpNameGrammar}
	schema.nameMaps = map[string]*nameMap{
		"properties":        schemaNames,
		"patternProperties": schemaNames,
		"$defs":             schemaNames,
		"definitions":       schemaNames,
		"dependentSchemas":  schemaNames,
		"dependentRequired": {nameListEntries: true, name: mcpNameGrammar},
		"dependencies":      {entry: schema, objectEntries: true, nameListEntries: true, name: mcpNameGrammar},
	}
	schema.fields = map[string]*stripShape{
		"items":                 schemaOrList,
		"additionalItems":       schema,
		"additionalProperties":  schema,
		"unevaluatedItems":      schema,
		"unevaluatedProperties": schema,
		"propertyNames":         schema,
		"contains":              schema,
		"not":                   schema,
		"if":                    schema,
		"then":                  schema,
		"else":                  schema,
		"prefixItems":           schemaList,
		"allOf":                 schemaList,
		"anyOf":                 schemaList,
		"oneOf":                 schemaList,
	}
	schema.structural = map[string]bool{
		"type": true, "format": true, "$ref": true, "required": true,
		"minLength": true, "maxLength": true, "minimum": true, "maximum": true,
		"exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true,
		"minItems": true, "maxItems": true, "minProperties": true, "maxProperties": true,
		"uniqueItems": true,
	}
	// schemaOrList behaves as a schema when the value is an object.
	schemaOrList.nameMaps = schema.nameMaps
	schemaOrList.fields = schema.fields
	schemaOrList.structural = schema.structural
	tool := &stripShape{fields: map[string]*stripShape{"inputSchema": schema}}
	return &stripShape{items: tool}
}

// policyCeilingShape returns the shape of a resource's policy_ceiling
// for resourceType (nil: generic strip).
func policyCeilingShape(resourceType domain.ResourceType) *stripShape {
	switch resourceType {
	case domain.ResMCP:
		return mcpPolicyLayerShape
	case domain.ResSSH:
		return sshCeilingShape
	default:
		return nil
	}
}

// policyConstraintsShape returns the shape of a grant's constraints for
// resourceType (nil: generic strip). Only mcp constraints carry a name
// map a reader uses (per_tool: the mcp driver folds it, the runtime
// reads it).
func policyConstraintsShape(resourceType domain.ResourceType) *stripShape {
	if resourceType == domain.ResMCP {
		return mcpPolicyLayerShape
	}
	return nil
}

// toolsSnapshotShape returns the shape of a resource's tools_snapshot
// for resourceType (nil: generic strip).
func toolsSnapshotShape(resourceType domain.ResourceType) *stripShape {
	if resourceType == domain.ResMCP {
		return mcpToolsSnapshotShape
	}
	return nil
}

// safeConfigJSON parses raw config, strips secret keys with the generic
// shape (no name exemptions), and re-marshals. Used for endpoint_config,
// which is never name-keyed. Invalid JSON degrades to an empty object
// (never echo unparsed bytes).
func safeConfigJSON(raw json.RawMessage) json.RawMessage {
	return safeJSONWithShape(raw, nil)
}

// safeCeilingJSON is safeConfigJSON for a policy_ceiling: name-keyed
// maps of resourceType (mcp per_tool, ssh host_groups) keep their names
// (S-386).
func safeCeilingJSON(resourceType domain.ResourceType, raw json.RawMessage) json.RawMessage {
	return safeJSONWithShape(raw, policyCeilingShape(resourceType))
}

// safeConstraintsJSON is safeConfigJSON for a grant's constraints: mcp
// per_tool keeps its tool names (S-386).
func safeConstraintsJSON(resourceType domain.ResourceType, raw json.RawMessage) json.RawMessage {
	return safeJSONWithShape(raw, policyConstraintsShape(resourceType))
}

// safeToolsSnapshotJSON is safeConfigJSON for a tools_snapshot: JSON
// Schema parameter and definition names in an mcp snapshot are kept
// (S-386).
func safeToolsSnapshotJSON(resourceType domain.ResourceType, raw json.RawMessage) json.RawMessage {
	return safeJSONWithShape(raw, toolsSnapshotShape(resourceType))
}

func safeJSONWithShape(raw json.RawMessage, shape *stripShape) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return json.RawMessage(`{}`)
	}
	stripped, err := json.Marshal(stripWithShape(parsed, shape))
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return stripped
}

func (s *Server) internalPolicy(w http.ResponseWriter, r *http.Request) {
	agentID := strings.TrimSpace(r.URL.Query().Get("agent"))
	if agentID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "agent query parameter is required")
		return
	}
	if !validAgentID(agentID) {
		writeError(w, http.StatusBadRequest, "invalid_agent_id", "agent query parameter must be a well-formed UUID")
		return
	}
	snap, err := s.buildPolicySnapshot(r.Context(), agentID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	body, err := json.Marshal(snap)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to encode policy")
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	if match := r.Header.Get("If-None-Match"); match != "" && etagsMatch(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// etagsMatch compares an If-None-Match header (possibly a comma list or
// W/ weak prefix) against the strong ETag.
func etagsMatch(ifNoneMatch, etag string) bool {
	weak := strings.TrimPrefix(etag, "W/")
	for _, cand := range strings.Split(ifNoneMatch, ",") {
		c := strings.TrimSpace(cand)
		if c == "*" {
			return true
		}
		if strings.TrimPrefix(c, "W/") == weak {
			return true
		}
	}
	return false
}

// buildPolicySnapshot assembles the effective policy document for one
// agent. Deprecated resources and grants pointing at missing resources
// are skipped (fail-closed: nothing surfaced that isn't live).
func (s *Server) buildPolicySnapshot(ctx context.Context, agentID string) (*policySnapshot, error) {
	agent, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	snap := &policySnapshot{
		AgentID: agent.ID,
		Grants:  []policyGrant{},
	}
	if agent.SquadID != "" {
		squad, err := s.store.GetSquad(ctx, agent.SquadID)
		switch {
		case err == nil && squad != nil:
			snap.SquadNamespace = squadWorkloadNamespace(squad)
		case err != nil && !isNotFound(err):
			return nil, err
		}
	}
	identity, err := s.store.GetAgentIdentity(ctx, agent.ID)
	switch {
	case err == nil && identity != nil:
		snap.CredentialHash = identity.CredentialHash
		snap.Generation = identity.Generation
	case err != nil && !isNotFound(err):
		return nil, err
	}
	perms, err := s.store.ListAgentPermissions(ctx, agent.ID)
	if err != nil {
		return nil, err
	}
	gate := platformGrantGate{s: s}
	for _, perm := range perms {
		resource, err := s.liveGrantResource(ctx, gate, perm)
		if err != nil {
			return nil, err
		}
		if resource != nil {
			snap.Grants = append(snap.Grants, newPolicyGrant(perm, resource))
		}
	}
	if hasGitGrant(snap.Grants) {
		gated, err := s.gitGatedRepos(ctx)
		if err != nil {
			return nil, err
		}
		snap.GitGatedRepos = gated
	}
	return snap, nil
}

func hasGitGrant(grants []policyGrant) bool {
	for _, g := range grants {
		if g.ResourceType == string(domain.ResGit) {
			return true
		}
	}
	return false
}

// gitGatedRepos is the git_gated_repos list (ADR-0025 D2): one entry per
// active git resource whose ceiling sets a non-empty push_refs_confirm,
// sorted and deduplicated so the snapshot (and its ETag) is stable.
// Deprecated resources are left out like their grants; deleted ones are
// gone from the registry. One registry read per snapshot, only for agents
// holding a live git grant; the gateway's TTL+ETag cache bounds the rate.
//
// Every value the gateway cannot read gates (it reads the list fail
// closed), so a ceiling whose push_refs_confirm or repos_allow is not a
// list of strings is passed through as is. The one exception is a
// base_url that is not an http(s) URL with a host: the gateway could not
// place that entry and would gate every push of every agent holding a
// git grant, while the resource itself can carry no push (the gateway's
// git driver refuses such a base_url, and the API refuses to store one),
// so its entry is left out.
func (s *Server) gitGatedRepos(ctx context.Context) ([]gitGatedRepo, error) {
	resources, err := s.store.ListResources(ctx, domain.ResGit)
	if err != nil {
		return nil, err
	}
	var out []gitGatedRepo
	seen := map[string]bool{}
	for _, res := range resources {
		if res.Status != domain.ResourceActive {
			continue
		}
		entry, ok := newGitGatedRepo(res)
		if !ok {
			continue
		}
		key, err := json.Marshal(entry)
		if err != nil || seen[string(key)] {
			continue
		}
		seen[string(key)] = true
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.BaseURL != b.BaseURL {
			return a.BaseURL < b.BaseURL
		}
		if ra, rb := string(a.Repos), string(b.Repos); ra != rb {
			return ra < rb
		}
		return string(a.PushRefsConfirm) < string(b.PushRefsConfirm)
	})
	return out, nil
}

// newGitGatedRepo is res's git_gated_repos entry, or false when its
// ceiling sets no gate (push_refs_confirm absent, null or []).
func newGitGatedRepo(res *domain.RegistryResource) (gitGatedRepo, bool) {
	var ceiling map[string]json.RawMessage
	if err := json.Unmarshal(res.PolicyCeiling, &ceiling); err != nil {
		// An unreadable ceiling cannot hold a gate the CP accepted.
		return gitGatedRepo{}, false
	}
	confirm := compactJSON(ceiling["push_refs_confirm"])
	if confirm == nil {
		return gitGatedRepo{}, false
	}
	var list []string
	if json.Unmarshal(confirm, &list) == nil && len(list) == 0 {
		return gitGatedRepo{}, false
	}
	repos := compactJSON(ceiling["repos_allow"])
	if repos == nil {
		repos = json.RawMessage(`null`)
	}
	var cfg struct {
		BaseURL string `json:"base_url"`
	}
	_ = json.Unmarshal(res.EndpointConfig, &cfg)
	base, ok := gatedBaseURL(cfg.BaseURL)
	if !ok {
		return gitGatedRepo{}, false
	}
	return gitGatedRepo{BaseURL: base, Repos: repos, PushRefsConfirm: confirm}, true
}

// compactJSON is raw without insignificant whitespace, or nil when raw is
// absent or null.
func compactJSON(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, t); err != nil {
		return t
	}
	return buf.Bytes()
}

// gatedBaseURL is base_url as the gateway needs it to place a gate:
// scheme, host, port and path. User info, query and fragment are dropped
// (the snapshot goes to the gateway for every agent with a git grant).
// false when base_url is not an http(s) URL with a host, the same test
// as the gateway git driver's joinURL: such a resource serves no push.
func gatedBaseURL(raw string) (string, bool) {
	if !egresspolicy.PlaceableGitBaseURL(raw) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	u.User = nil
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	return u.String(), true
}

// newPolicyGrant is one grant as the gateway sees it, with secrets
// stripped from config, constraints, ceiling and tools snapshot. An mcp
// ceiling carries the drift-pending tool names in tools_deny (S-387).
func newPolicyGrant(perm *domain.AgentPermission, resource *domain.RegistryResource) policyGrant {
	return policyGrant{
		ResourceID:    resource.ID,
		ResourceType:  string(resource.Type),
		Config:        safeConfigJSON(resource.EndpointConfig),
		Constraints:   safeConstraintsJSON(resource.Type, perm.Constraints),
		Ceiling:       safeCeilingJSON(resource.Type, effectiveMCPCeiling(resource)),
		RiskTier:      resource.RiskTier,
		EgressClass:   resource.EgressClass,
		ToolsSnapshot: safeToolsSnapshotJSON(resource.Type, resource.ToolsSnapshot),
		ToolsHash:     resource.ToolsHash,
	}
}

// liveGrantResource is the active resource behind a grant, or nil when the
// grant is inert (platform gate), its resource is gone, or the resource is
// not active.
func (s *Server) liveGrantResource(ctx context.Context, gate platformGrantGate, perm *domain.AgentPermission) (*domain.RegistryResource, error) {
	inert, err := gate.inert(ctx, perm)
	if err != nil {
		return nil, err
	}
	if inert {
		return nil, nil
	}
	resource, err := s.store.GetResource(ctx, perm.ResourceType, perm.ResourceID)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if resource.Status != domain.ResourceActive {
		return nil, nil
	}
	return resource, nil
}

// platformGrantGate (S-390, ADR-0023 D6) leaves the system-web grant out
// of the policy snapshot (and activeGrantFor) while the platform web_fetch
// built-in is disabled. The tool gateway's /v1/web/fetch checks only for a
// `web` grant, not the built-in flag, so without this an agent holding
// system-web could fetch through the gateway with its own credential
// while a platform admin has web_fetch turned off. Since S-390 owners can
// grant web_fetch (and so system-web) whatever the flag says, so the flag
// is applied here, at read time: toggling it needs no re-derivation of
// stored grants, and reaches the gateway within its policy TTL. A missing
// flag row counts as disabled (fail closed). Owner-registered `web`
// resources are explicit resource grants and are not affected. The flag
// is read at most once per snapshot.
type platformGrantGate struct {
	s       *Server
	loaded  bool
	enabled bool
}

func (g *platformGrantGate) inert(ctx context.Context, perm *domain.AgentPermission) (bool, error) {
	if !isSystemWebGrant(perm.ResourceType, perm.ResourceID) {
		return false, nil
	}
	if !g.loaded {
		tool, err := g.s.store.GetBuiltinTool(ctx, domain.BuiltinToolWebFetch)
		switch {
		case err == nil:
			g.enabled = tool.Enabled
		case isNotFound(err):
			g.enabled = false
		default:
			return false, err
		}
		g.loaded = true
	}
	return !g.enabled, nil
}

// errGrantNotHeld: the agent holds no active grant on the resource.
var errGrantNotHeld = errors.New("agent holds no active grant on resource")

// activeGrantFor returns the agent's grant on resourceID and the
// resource it points at, using exactly the source and liveness rules
// of buildPolicySnapshot (ListAgentPermissions; grants on missing or
// non-active resources are skipped). An unknown agent holds no grant.
// errGrantNotHeld when nothing matches; any other error is a store
// failure the caller maps to 5xx (never to "granted").
//
// S-359 PR-1: the control plane's second layer behind the tool
// gateway — /internal/v1/credentials and /confirmation/check answer
// only for (agent, resource) pairs the policy snapshot would surface.
func (s *Server) activeGrantFor(ctx context.Context, agentID, resourceID string) (*domain.AgentPermission, *domain.RegistryResource, error) {
	perms, err := s.store.ListAgentPermissions(ctx, agentID)
	if err != nil {
		if isNotFound(err) {
			return nil, nil, errGrantNotHeld
		}
		return nil, nil, err
	}
	gate := platformGrantGate{s: s}
	for _, perm := range perms {
		if perm.ResourceID != resourceID {
			continue
		}
		resource, err := s.liveGrantResource(ctx, gate, perm)
		if err != nil {
			return nil, nil, err
		}
		if resource != nil {
			return perm, resource, nil
		}
	}
	return nil, nil, errGrantNotHeld
}
