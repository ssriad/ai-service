// Package execctxsig enforces [25 §8]'s two-parameter convention:
//
//	func (…) Method(ctx context.Context, ec *execctx.ExecutionContext, …) …
//
// This analyzer answers [25] Q1 — whether [ADR-0000 P18] is machine-enforceable
// across interface embedding and generics, or silently degrades to a convention.
// Four documents ([06], [18], [19], [23]) rely on P18 for tenancy, correlation,
// and budget guarantees, so the answer matters more than the rule.
//
// Scope: exported methods and functions in the application and port layers
// (internal/app/...). [25 §8] names two exceptions, both recognised structurally
// rather than by annotation:
//
//  1. Pure helpers — no I/O, no ports, no time, no randomness. Detected as
//     functions taking neither context nor any interface-typed parameter.
//  2. Adapter internals below the port boundary — excluded by package path.
package execctxsig

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const doc = `check that exported application-layer methods carry (context.Context, *execctx.ExecutionContext)

[ADR-0000 P18] makes ExecutionContext mandatory on every runtime operation.
[25 §8] fixes the signature shape. This analyzer enforces it.`

var Analyzer = &analysis.Analyzer{
	Name:     "execctxsig",
	Doc:      doc,
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

// enforcedPrefixes are the layers where the convention binds. Adapters below
// the port boundary are deliberately excluded ([25 §8] exception 2).
var enforcedPrefixes = []string{
	"/internal/app/",
}

func run(pass *analysis.Pass) (any, error) {
	if !enforced(pass.Pkg.Path()) {
		return nil, nil
	}

	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	// Interface methods matter as much as concrete ones: a port declaring a
	// method without the pair would let an adapter satisfy it without the
	// context, which is exactly the hole P18 exists to close.
	insp.Preorder([]ast.Node{(*ast.FuncDecl)(nil), (*ast.InterfaceType)(nil)}, func(n ast.Node) {
		switch node := n.(type) {
		case *ast.FuncDecl:
			checkFunc(pass, node)
		case *ast.InterfaceType:
			checkInterface(pass, node)
		}
	})
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl) {
	if fn.Name == nil || !fn.Name.IsExported() || fn.Type.Params == nil {
		return
	}
	// Constructors are wiring, not runtime operations ([03 §3.7]).
	if strings.HasPrefix(fn.Name.Name, "New") {
		return
	}
	if exempt(pass, fn.Type.Params) {
		return
	}
	checkParams(pass, fn.Pos(), fn.Name.Name, fn.Type.Params, pass.TypesInfo)
}

func checkInterface(pass *analysis.Pass, it *ast.InterfaceType) {
	if it.Methods == nil {
		return
	}
	for _, field := range it.Methods.List {
		// An embedded interface has no names; its own declaration is checked
		// where it is defined. This is how embedding is handled without
		// double-reporting or missing methods.
		if len(field.Names) == 0 {
			continue
		}
		ft, ok := field.Type.(*ast.FuncType)
		if !ok || ft.Params == nil {
			continue
		}
		for _, name := range field.Names {
			if !name.IsExported() {
				continue
			}
			if exempt(pass, ft.Params) {
				continue
			}
			checkParams(pass, name.Pos(), name.Name, ft.Params, pass.TypesInfo)
		}
	}
}

// exempt implements [25 §8] exception 1: a pure helper takes no context and no
// interface-typed parameter, so it performs no I/O and calls no port.
func exempt(pass *analysis.Pass, params *ast.FieldList) bool {
	if params == nil || len(params.List) == 0 {
		return true
	}
	for _, f := range params.List {
		tv, ok := pass.TypesInfo.Types[f.Type]
		if !ok {
			continue
		}
		if isContext(tv.Type) {
			return false // takes a context: not a pure helper
		}
		if _, isIface := tv.Type.Underlying().(*types.Interface); isIface {
			return false // takes a port: not a pure helper
		}
	}
	return true
}

func checkParams(pass *analysis.Pass, pos token.Pos, name string, params *ast.FieldList, info *types.Info) {
	flat := flatten(params, info)

	if len(flat) < 2 {
		report(pass, pos, name, "takes fewer than two parameters")
		return
	}
	if !isContext(flat[0]) {
		report(pass, pos, name, "first parameter is not context.Context")
		return
	}
	if !isExecCtx(flat[1]) {
		report(pass, pos, name,
			"second parameter is not *execctx.ExecutionContext ([ADR-0000 P18], [25 §8])")
	}
}

// flatten expands grouped parameters — `func F(a, b string)` is two params —
// so position checks are not fooled by grouping.
func flatten(params *ast.FieldList, info *types.Info) []types.Type {
	var out []types.Type
	for _, f := range params.List {
		tv, ok := info.Types[f.Type]
		if !ok {
			out = append(out, nil)
			continue
		}
		n := len(f.Names)
		if n == 0 {
			n = 1 // unnamed parameter
		}
		for i := 0; i < n; i++ {
			out = append(out, tv.Type)
		}
	}
	return out
}

func isContext(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Name() == "Context" &&
		obj.Pkg() != nil && obj.Pkg().Path() == "context"
}

// isExecCtx resolves through pointers and type parameters. Generics are the
// reason this is not a simple string match: a constrained type parameter must
// still resolve to the concrete type.
func isExecCtx(t types.Type) bool {
	if t == nil {
		return false
	}
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if tp, ok := t.(*types.TypeParam); ok {
		// A type parameter satisfies the rule only if its constraint names
		// the concrete type — otherwise it is an escape hatch.
		if tp.Constraint() != nil {
			return typeSetContains(tp.Constraint())
		}
		return false
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Name() == "ExecutionContext" &&
		obj.Pkg() != nil && strings.HasSuffix(obj.Pkg().Path(), "platform/execctx")
}

func typeSetContains(constraint types.Type) bool {
	iface, ok := constraint.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for i := 0; i < iface.NumEmbeddeds(); i++ {
		if isExecCtx(iface.EmbeddedType(i)) {
			return true
		}
	}
	return false
}

func enforced(pkgPath string) bool {
	for _, p := range enforcedPrefixes {
		if strings.Contains(pkgPath, strings.Trim(p, "/")) {
			return true
		}
	}
	return false
}

func report(pass *analysis.Pass, pos token.Pos, name, msg string) {
	pass.Reportf(pos, "%s: %s", name, msg)
}
