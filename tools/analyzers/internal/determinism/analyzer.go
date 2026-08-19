// Package determinism enforces [25 §9] and [ADR-0000 P9]: no wall-clock reads,
// no unseeded randomness, and no order-dependent map iteration in packages on
// the decision path.
//
// These are correctness rules, not style. Each violation is silent until it
// corrupts a replay ([06 §3.14]) or a workflow re-execution ([07 §3.7]) months
// after the code was written and approved. Map iteration is the worst: Go
// randomises it deliberately, so the bug appears intermittently and only under
// replay.
package determinism

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const doc = `forbid time.Now, rand, and order-dependent map iteration in decision-path packages ([ADR-0000 P9], [25 §9])`

var Analyzer = &analysis.Analyzer{
	Name:     "determinism",
	Doc:      doc,
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

// enforced packages are the decision path: domain and application logic whose
// output must replay identically. Adapters may read the clock (an HTTP client
// needs timeouts); the clock port (platform/clock) is the sanctioned source.
func enforced(pkg string) bool {
	if strings.Contains(pkg, "internal/platform/clock") {
		return false // the sanctioned time source
	}
	return strings.Contains(pkg, "internal/domain") ||
		strings.Contains(pkg, "internal/app")
}

func run(pass *analysis.Pass) (any, error) {
	if !enforced(pass.Pkg.Path()) {
		return nil, nil
	}
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	insp.Preorder([]ast.Node{(*ast.CallExpr)(nil), (*ast.RangeStmt)(nil)}, func(n ast.Node) {
		switch node := n.(type) {
		case *ast.CallExpr:
			checkCall(pass, node)
		case *ast.RangeStmt:
			checkRange(pass, node)
		}
	})
	return nil, nil
}

func checkCall(pass *analysis.Pass, call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return
	}
	// Resolve to the imported package, not just the local identifier name, so
	// a shadowing variable named `time` does not produce a false positive.
	obj := pass.TypesInfo.Uses[x]
	pkgName, ok := obj.(*types.PkgName)
	if !ok {
		return
	}
	path := pkgName.Imported().Path()

	switch {
	case path == "time" && sel.Sel.Name == "Now":
		pass.Reportf(call.Pos(),
			"time.Now() in a decision path breaks replay ([ADR-0000 P9]); inject time via platform/clock ([25 §9])")
	case path == "math/rand" || path == "crypto/rand":
		pass.Reportf(call.Pos(),
			"%s in a decision path breaks replay; the engine supplies recorded randomness ([07 §3.7])", path)
	}
}

// checkRange flags iteration over a map whose body appends to a slice or
// writes to a builder — the shape where iteration order affects output. A map
// range that only reads (e.g. summing values) is order-independent and allowed.
func checkRange(pass *analysis.Pass, rng *ast.RangeStmt) {
	tv, ok := pass.TypesInfo.Types[rng.X]
	if !ok {
		return
	}
	if _, isMap := tv.Type.Underlying().(*types.Map); !isMap {
		return
	}
	if orderSensitiveBody(rng.Body) {
		pass.Reportf(rng.Pos(),
			"map iteration whose result order matters breaks replay ([ADR-0000 P9]); "+
				"collect keys and sort, or use an ordered structure ([25 §9])")
	}
}

// orderSensitiveBody is a conservative heuristic: it flags a range body that
// appends to a slice or writes to a strings.Builder, since those preserve
// iteration order into the output. It deliberately errs toward flagging —
// [25] Q2 chose the conservative-and-noisy reading over precise-and-permissive,
// because a missed determinism bug surfaces only under replay.
func orderSensitiveBody(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "append" {
			found = true
			return false
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if sel.Sel.Name == "WriteString" || sel.Sel.Name == "Write" || sel.Sel.Name == "WriteByte" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}
