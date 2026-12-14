package config

// S-394: LoadWithoutAuth skips the auth-mode checks, so a binary that
// serves the HTTP API must never call it: it would start with no auth mode
// at all. Only cmd/embed-backfill (no HTTP API) may. This guard parses
// every Go file of the control-plane module and fails on any other caller.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

var loadWithoutAuthAllowed = map[string]bool{
	"cmd/embed-backfill/main.go": true,
}

func TestLoadWithoutAuthOnlyInEmbedBackfill(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	seenAllowed := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		// The config package defines and tests the function itself.
		if strings.HasPrefix(rel, "internal/config/") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "LoadWithoutAuth" {
				if loadWithoutAuthAllowed[rel] {
					seenAllowed++
				} else {
					callers = append(callers, rel)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(callers) > 0 {
		t.Fatalf("config.LoadWithoutAuth may only be used by cmd/embed-backfill (it skips the auth-mode checks); also used in: %v", callers)
	}
	// The walk must have seen the allowed caller, or it scanned the wrong tree.
	if seenAllowed == 0 {
		t.Fatalf("no LoadWithoutAuth call found in cmd/embed-backfill under %s: the guard scanned the wrong tree", root)
	}
}
