package domain

// S-390 (ADR-0023): per-agent built-in tool grants.
//
// A built-in tool reaches an agent's runtime only when BOTH the platform
// flag (builtin_tools_config.enabled, ADR-0012) and the agent's own grant
// (agent_builtin_grants, one row per tool) allow it. Owners manage grants
// per group in the UI, with per-tool toggles, so storage is per tool.
//
// browser is deliberately in no group: it stays governed by the Web
// Browser resource grant (an mcp grant on a driver=browser resource,
// ADR-0014/ADR-0022).

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Built-in tool group keys (stable API identifiers; labels are UI text).
const (
	BuiltinGroupFiles      = "files"
	BuiltinGroupMemory     = "memory"
	BuiltinGroupScheduling = "scheduling"
	BuiltinGroupSessions   = "sessions"
	BuiltinGroupBoard      = "board"
	BuiltinGroupMessaging  = "messaging"
	BuiltinGroupSubagents  = "subagents"
	BuiltinGroupWeb        = "web"
	BuiltinGroupShell      = "shell"
)

// BuiltinToolGroup is one owner-facing group of grantable built-ins.
type BuiltinToolGroup struct {
	Key   string
	Label string
	Tools []string
}

// BuiltinToolGroups lists the grantable built-ins by group, in UI order.
// Every name in BuiltinToolNames except browser is in exactly one group
// (pinned by TestBuiltinToolGroupsCoverEveryGrantableTool).
//
// Group membership is PRIVILEGE-BEARING. Adding a tool to a group does
// NOT give it to existing agents: grants are stored per tool, so an
// existing agent holds exactly the tools it was granted. The new tool
// reaches only agents created afterwards (through
// DefaultNewAgentBuiltinGrants, when its group is a default group) or
// agents whose owner grants it. Handing it to existing agents is a
// deliberate decision that needs its own migration (as 0076 did for the
// initial set). Moving a tool between groups changes the UI grouping
// only; no stored grant changes.
var BuiltinToolGroups = []BuiltinToolGroup{
	{Key: BuiltinGroupFiles, Label: "File Permissions", Tools: []string{BuiltinToolRead, BuiltinToolWrite, BuiltinToolEdit, BuiltinToolApplyPatch}},
	{Key: BuiltinGroupMemory, Label: "Memory", Tools: []string{BuiltinToolMemorySearch}},
	{Key: BuiltinGroupScheduling, Label: "Scheduling", Tools: []string{BuiltinToolCron, BuiltinToolWaitFor}},
	{Key: BuiltinGroupSessions, Label: "Sessions", Tools: []string{BuiltinToolSessionsList, BuiltinToolSessionsHistory, BuiltinToolSessionStatus}},
	{Key: BuiltinGroupBoard, Label: "Kanban Board", Tools: []string{
		BuiltinToolBoardCreateTask, BuiltinToolBoardAssign, BuiltinToolBoardClaim, BuiltinToolBoardComplete,
		BuiltinToolBoardBlock, BuiltinToolBoardUnblock, BuiltinToolBoardReopen, BuiltinToolBoardRequestChanges,
		BuiltinToolBoardApprove,
	}},
	{Key: BuiltinGroupMessaging, Label: "Messaging", Tools: []string{BuiltinToolSendMessage, BuiltinToolSendInbox, BuiltinToolNotifyOwner}},
	{Key: BuiltinGroupSubagents, Label: "Subagents", Tools: []string{BuiltinToolSpawnSubagent}},
	{Key: BuiltinGroupWeb, Label: "Web Permissions", Tools: []string{BuiltinToolWebFetch, BuiltinToolWebSearch}},
	{Key: BuiltinGroupShell, Label: "Shell", Tools: []string{BuiltinToolExec, BuiltinToolProcess}},
}

// builtinGroupsNotDefault are the groups a NEW agent does not get. Web
// reaches the internet and shell runs arbitrary commands; the owner opts
// in per agent.
var builtinGroupsNotDefault = map[string]bool{BuiltinGroupWeb: true, BuiltinGroupShell: true}

// BuiltinToolGroupOf returns the group key of a grantable built-in.
func BuiltinToolGroupOf(name string) (string, bool) {
	for _, g := range BuiltinToolGroups {
		for _, t := range g.Tools {
			if t == name {
				return g.Key, true
			}
		}
	}
	return "", false
}

// IsGrantableBuiltinTool reports whether name may be stored as a
// per-agent built-in grant: a known built-in that is in a group. False
// for browser and for unknown names.
func IsGrantableBuiltinTool(name string) bool {
	_, ok := BuiltinToolGroupOf(name)
	return ok
}

// AllGrantableBuiltinTools returns every grantable built-in in canonical
// (BuiltinToolNames) order: the set migration 0076 backfilled for every
// agent that existed when it ran.
func AllGrantableBuiltinTools() []string {
	out := make([]string, 0, len(BuiltinToolNames))
	for _, n := range BuiltinToolNames {
		if IsGrantableBuiltinTool(n) {
			out = append(out, n)
		}
	}
	return out
}

// DefaultNewAgentBuiltinGrants returns the tools a newly created agent
// holds: every group except web and shell, in canonical order.
func DefaultNewAgentBuiltinGrants() []string {
	out := make([]string, 0, len(BuiltinToolNames))
	for _, n := range BuiltinToolNames {
		g, ok := BuiltinToolGroupOf(n)
		if ok && !builtinGroupsNotDefault[g] {
			out = append(out, n)
		}
	}
	return out
}

// CanonicalBuiltinGrants drops names that are not grantable built-ins
// (unknown names stored by a newer or older control plane, browser),
// removes duplicates and orders the rest like BuiltinToolNames. Reads
// use it so an unexpected stored name is ignored, never an error.
func CanonicalBuiltinGrants(names []string) []string {
	held := make(map[string]bool, len(names))
	for _, n := range names {
		held[n] = true
	}
	out := make([]string, 0, len(held))
	for _, n := range BuiltinToolNames {
		if held[n] && IsGrantableBuiltinTool(n) {
			out = append(out, n)
		}
	}
	return out
}

// BuiltinGrantsETag is the version tag of an agent's canonical granted
// set: sha256 hex over the names joined by "\n". Both stores use it for
// the If-Match compare-and-set and the handler for the ETag header, so
// they always agree.
func BuiltinGrantsETag(canonical []string) string {
	sum := sha256.Sum256([]byte(strings.Join(canonical, "\n")))
	return hex.EncodeToString(sum[:])
}
