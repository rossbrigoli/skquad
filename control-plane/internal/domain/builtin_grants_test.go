package domain

import (
	"slices"
	"testing"
)

func TestBuiltinToolGroupsCoverEveryGrantableTool(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	keys := map[string]bool{}
	for _, g := range BuiltinToolGroups {
		if g.Key == "" || g.Label == "" || len(g.Tools) == 0 {
			t.Fatalf("group %+v needs a key, a label and tools", g)
		}
		if keys[g.Key] {
			t.Fatalf("duplicate group key %q", g.Key)
		}
		keys[g.Key] = true
		for _, tool := range g.Tools {
			if !IsBuiltinToolName(tool) {
				t.Fatalf("group %s lists unknown tool %q", g.Key, tool)
			}
			if prev, ok := seen[tool]; ok {
				t.Fatalf("tool %s is in groups %s and %s", tool, prev, g.Key)
			}
			seen[tool] = g.Key
		}
	}
	for _, name := range BuiltinToolNames {
		_, grouped := seen[name]
		if name == BuiltinToolBrowser {
			if grouped {
				t.Fatal("browser must stay outside every group (governed by the Web Browser resource grant)")
			}
			continue
		}
		if !grouped {
			t.Fatalf("built-in %s is in no group", name)
		}
	}
	if len(seen) != len(BuiltinToolNames)-1 {
		t.Fatalf("grouped %d tools, want %d", len(seen), len(BuiltinToolNames)-1)
	}
}

func TestBuiltinToolGroupOrder(t *testing.T) {
	t.Parallel()
	var keys []string
	for _, g := range BuiltinToolGroups {
		keys = append(keys, g.Key)
	}
	want := []string{"files", "memory", "scheduling", "sessions", "board", "messaging", "subagents", "web", "shell"}
	if !slices.Equal(keys, want) {
		t.Fatalf("group order = %v, want %v", keys, want)
	}
}

func TestIsGrantableBuiltinTool(t *testing.T) {
	t.Parallel()
	if IsGrantableBuiltinTool(BuiltinToolBrowser) {
		t.Fatal("browser is not grantable")
	}
	if IsGrantableBuiltinTool("not_a_tool") {
		t.Fatal("unknown names are not grantable")
	}
	if !IsGrantableBuiltinTool(BuiltinToolBoardUnblock) {
		t.Fatal("board.unblock is grantable")
	}
	if g, ok := BuiltinToolGroupOf(BuiltinToolProcess); !ok || g != BuiltinGroupShell {
		t.Fatalf("process group = %q, %v", g, ok)
	}
}

func TestDefaultNewAgentBuiltinGrantsExcludeWebAndShell(t *testing.T) {
	t.Parallel()
	defaults := DefaultNewAgentBuiltinGrants()
	for _, banned := range []string{BuiltinToolWebFetch, BuiltinToolWebSearch, BuiltinToolExec, BuiltinToolProcess, BuiltinToolBrowser} {
		if slices.Contains(defaults, banned) {
			t.Fatalf("defaults must not contain %s", banned)
		}
	}
	if len(defaults) != len(AllGrantableBuiltinTools())-4 {
		t.Fatalf("defaults = %d tools, want every grantable tool but the 4 web/shell ones", len(defaults))
	}
	for _, must := range []string{BuiltinToolRead, BuiltinToolMemorySearch, BuiltinToolCron, BuiltinToolSessionStatus, BuiltinToolBoardApprove, BuiltinToolSendMessage, BuiltinToolSpawnSubagent} {
		if !slices.Contains(defaults, must) {
			t.Fatalf("defaults must contain %s", must)
		}
	}
	if !slices.Equal(defaults, CanonicalBuiltinGrants(defaults)) {
		t.Fatal("defaults must already be canonical")
	}
}

func TestAllGrantableBuiltinTools(t *testing.T) {
	t.Parallel()
	all := AllGrantableBuiltinTools()
	if len(all) != 27 {
		t.Fatalf("grantable = %d, want 27", len(all))
	}
	if slices.Contains(all, BuiltinToolBrowser) {
		t.Fatal("browser is not grantable")
	}
}

func TestCanonicalBuiltinGrants(t *testing.T) {
	t.Parallel()
	got := CanonicalBuiltinGrants([]string{"write", "future_tool", "read", "browser", "read", "exec"})
	want := []string{"exec", "read", "write"}
	if !slices.Equal(got, want) {
		t.Fatalf("canonical = %v, want %v", got, want)
	}
	if len(CanonicalBuiltinGrants(nil)) != 0 {
		t.Fatal("nil canonicalises to empty")
	}
}

func TestBuiltinGrantsETag(t *testing.T) {
	t.Parallel()
	a := BuiltinGrantsETag([]string{"read", "write"})
	if a != BuiltinGrantsETag([]string{"read", "write"}) {
		t.Fatal("etag must be deterministic")
	}
	if a == BuiltinGrantsETag([]string{"read"}) || a == BuiltinGrantsETag(nil) {
		t.Fatal("etag must change with the set")
	}
	if len(a) != 64 {
		t.Fatalf("etag %q is not sha256 hex", a)
	}
}
