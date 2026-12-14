package domain

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAgentPermissionsETagIsTheSetNotTheRows(t *testing.T) {
	a := []*AgentPermission{
		{ID: "1", ResourceType: ResWeb, ResourceID: "w", GrantedBy: "u1", CreatedAt: time.Unix(1, 0)},
		{ID: "2", ResourceType: "rest", ResourceID: "r", Constraints: json.RawMessage(`{"methods":["GET"],"paths":["/a"]}`)},
	}
	// Other row ids, times, granter, order, key order, spacing: same set.
	b := []*AgentPermission{
		{ID: "9", ResourceType: "rest", ResourceID: "r", Constraints: json.RawMessage(`{ "paths": ["/a"], "methods": ["GET"] }`)},
		{ID: "8", ResourceType: ResWeb, ResourceID: "w", GrantedBy: "u2", CreatedAt: time.Unix(2, 0), Constraints: json.RawMessage(`{}`)},
	}
	if AgentPermissionsETag(a) != AgentPermissionsETag(b) {
		t.Fatal("equal grant sets must share an ETag")
	}
	// The legacy api alias is rest.
	c := []*AgentPermission{a[0], {ResourceType: "api", ResourceID: "r", Constraints: a[1].Constraints}}
	if AgentPermissionsETag(a) != AgentPermissionsETag(c) {
		t.Fatal("api and rest are one type")
	}
	for name, changed := range map[string][]*AgentPermission{
		"constraint": {a[0], {ResourceType: "rest", ResourceID: "r", Constraints: json.RawMessage(`{"methods":["POST"],"paths":["/a"]}`)}},
		"dropped":    {a[0]},
		"added":      {a[0], a[1], {ResourceType: "git", ResourceID: "g"}},
		"resource":   {a[0], {ResourceType: "rest", ResourceID: "r2", Constraints: a[1].Constraints}},
	} {
		if AgentPermissionsETag(changed) == AgentPermissionsETag(a) {
			t.Fatalf("%s: a changed set must change the ETag", name)
		}
	}
	if AgentPermissionsETag(nil) != AgentPermissionsETag([]*AgentPermission{}) {
		t.Fatal("empty sets share an ETag")
	}
}
