// Package errconstruct enforces [ADR-0037] and [25 §7]: no free-text error
// construction in platform code. Errors are built through the typed builder,
// which has no message field, so content cannot be interpolated into an error.
//
// This is [18 §3.13.2]'s content-leakage control made structural: with no
// string-formatted error available, `fmt.Errorf("failed for %v", request)`
// does not exist to be written. The check catches the constructs that would
// reintroduce it.
package errconstruct

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const doc = `forbid errors.New and fmt.Errorf in platform code ([ADR-0037], [25 §7])`

var Analyzer = &analysis.Analyzer{
	Name:     "errconstruct",
	Doc:      doc,
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

// enforced everywhere the platform authors errors: domain, app, and the
// adapters that must translate foreign errors into the taxonomy rather than
// wrapping them in prose. pkg/ (public SDK) and test files are exempt — the
// SDK renders errors for consumers, and tests assert on them.
func enforced(pkg string) bool {
	if strings.Contains(pkg, "/pkg/") || strings.HasPrefix(pkg, "pkg/") {
		return false
	}
	return strings.Contains(pkg, "internal/")
}

func run(pass *analysis.Pass) (any, error) {
	if !enforced(pass.Pkg.Path()) {
		return nil, nil
	}
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	insp.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node) {
		call := n.(*ast.CallExpr)
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return
		}
		obj := pass.TypesInfo.Uses[x]
		pkgName, ok := obj.(*types.PkgName)
		if !ok {
			return
		}
		path := pkgName.Imported().Path()

		switch {
		case path == "errors" && sel.Sel.Name == "New":
			pass.Reportf(call.Pos(),
				"errors.New constructs a free-text error; use the typed builder ([ADR-0037], [A7 §3.1]). "+
					"The error type has no message field precisely so content cannot leak ([18 §3.13.2])")
		case path == "fmt" && sel.Sel.Name == "Errorf":
			pass.Reportf(call.Pos(),
				"fmt.Errorf interpolates into a message and can leak request content; "+
					"use the typed builder with typed attributes ([ADR-0037], [A7 §3.1.2])")
		}
	})
	return nil, nil
}
