package cpclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const importPath = "github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"

// pkgFacts is what the guard needs to know about one package (non-test
// files only).
type pkgFacts struct {
	callsCP         bool // a string literal contains an /internal/v1/ path
	importsCPClient bool
	httpClientLits  []string
}

// TestEveryCPCallerUsesCPClient is the S-359 guard: a package that calls
// the control plane's /internal/v1 API must build its HTTP client with
// this package (so the projected ServiceAccount token is attached and
// the shared token is stripped) and must not build
// its own http.Client. Driver packages, which talk to agent-chosen
// upstreams, must never import this package.
func TestEveryCPCallerUsesCPClient(t *testing.T) {
	root := filepath.Join("..", "..")
	pkgs := map[string]*pkgFacts{}
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "vendor" || name == "testdata" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(path))
		pf := pkgs[dir]
		if pf == nil {
			pf = &pkgFacts{}
			pkgs[dir] = pf
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == importPath {
				pf.importsCPClient = true
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					// Path-shaped literals only ("/internal/v1", "/internal/v1/x",
					// "%s/internal/v1/..."), not prose that mentions the API.
					if v, err := strconv.Unquote(x.Value); err == nil &&
						(strings.Contains(v, "/internal/v1/") || strings.Contains(v, "/internal/v1?") ||
							strings.HasSuffix(v, "/internal/v1")) {
						pf.callsCP = true
					}
				}
			case *ast.SelectorExpr:
				// http.DefaultClient, http.Get/Post/Head/PostForm bypass any
				// configured client, so the workload token would be missing.
				if id, ok := x.X.(*ast.Ident); ok && id.Name == "http" {
					switch x.Sel.Name {
					case "DefaultClient", "Get", "Post", "Head", "PostForm":
						pf.httpClientLits = append(pf.httpClientLits, fset.Position(x.Pos()).String())
					}
				}
			case *ast.CallExpr:
				// new(http.Client)
				if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "new" && len(x.Args) == 1 {
					if sel, ok := x.Args[0].(*ast.SelectorExpr); ok && sel.Sel.Name == "Client" {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "http" {
							pf.httpClientLits = append(pf.httpClientLits, fset.Position(x.Pos()).String())
						}
					}
				}
			case *ast.CompositeLit:
				if sel, ok := x.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Client" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "http" {
						pf.httpClientLits = append(pf.httpClientLits, fset.Position(x.Pos()).String())
					}
				}
			}
			return true
		})
		return nil
	})
	require.NoError(t, err)

	var cpCallers []string
	for dir, pf := range pkgs {
		if strings.Contains(dir, "/internal/drivers") {
			require.Falsef(t, pf.importsCPClient,
				"%s: driver packages talk to agent-chosen upstreams and must not use the CP client (token leak)", dir)
		}
		if !pf.callsCP || strings.HasSuffix(dir, "/internal/cpclient") {
			continue
		}
		cpCallers = append(cpCallers, dir)
		require.Truef(t, pf.importsCPClient,
			"%s calls /internal/v1 but does not use cpclient.NewEndpointClient (the workload token would be missing)", dir)
		require.Emptyf(t, pf.httpClientLits,
			"%s calls /internal/v1 but builds its own http.Client; use cpclient.NewEndpointClient", dir)
	}
	// Sanity: the walk found the known CP clients, so the guard is live.
	require.GreaterOrEqual(t, len(cpCallers), 4, "expected policy, credentials, confirmation and usage; got %v", cpCallers)
}
