// Package importboundary enforces the dependency rule from [03 §9.1] as a
// blocking analyzer.
//
// The rule ([03 §3.2]): for a package P at layer L(P) importing Q,
//
//	L(Q) < L(P), or Q is permitted-shared, or L(P) = 5 (composition root).
//	Additionally L(Q) = 4 implies L(P) = 5 — only the composition root imports
//	an adapter.
//
// This is [ARCHITECTURE-REVIEW]'s "single most valuable gate for generated
// code": generated code cannot reach across a layer without the build failing,
// so the anti-corruption seams hold without a human noticing each violation.
package importboundary

import (
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const doc = `enforce the layer dependency rule ([03 §9.1])

Domain must not import application, ports, adapters, or generated code.
Application must not import adapters or generated code.
Only the composition root imports adapters.
Adapters must not import each other, except the shared LLM infrastructure
adapter/llm/shared and adapter/llm/conformance.`

var Analyzer = &analysis.Analyzer{
	Name: "importboundary",
	Doc:  doc,
	Run:  run,
}

type layer int

const (
	layerUnknown  layer = iota
	layerDomain         // L1
	layerApp            // L2 (+ L3 ports, co-located)
	layerAdapter        // L4
	layerRuntime        // L5 composition root
	layerPlatform       // cross-layer primitives, permitted-shared
	layerGen            // generated code
	layerPkg            // public SDK surface
	layerExternal       // third-party / stdlib
)

// permittedShared is the closed set from [03 §3.2.1]. Adding to it requires an
// ADR, so the set is a literal here rather than configuration — a config file
// would be the hole the rule leaks through.
var permittedShared = map[string]bool{
	"internal/platform/ids":     true,
	"internal/platform/errors":  true,
	"internal/platform/money":   true,
	"internal/platform/clock":   true,
	"internal/platform/execctx": true,
	"internal/platform/budget":  true,
	"internal/platform/obs":     true,
}

func classify(importPath string) layer {
	// Trim any module prefix: match on the internal/... suffix so the analyzer
	// is independent of the module name.
	p := importPath
	if i := strings.Index(p, "internal/"); i >= 0 {
		p = p[i:]
	} else if i := strings.Index(p, "/pkg/"); i >= 0 {
		p = p[i+1:]
	} else if i := strings.Index(p, "/gen/"); i >= 0 {
		p = "gen" + p[i+4:]
	}

	switch {
	case strings.HasPrefix(p, "internal/domain"):
		return layerDomain
	case strings.HasPrefix(p, "internal/app"):
		return layerApp
	case strings.HasPrefix(p, "internal/adapter"):
		return layerAdapter
	case strings.HasPrefix(p, "internal/runtime"):
		return layerRuntime
	case strings.HasPrefix(p, "internal/platform"):
		return layerPlatform
	case strings.HasPrefix(p, "gen"):
		return layerGen
	case strings.HasPrefix(p, "pkg/"):
		return layerPkg
	default:
		return layerExternal
	}
}

// adapterGroup returns the adapter family (e.g. "llm", "vector") so the one
// permitted intra-adapter edge — adapter/llm/shared ([03 §3.6.3]) — can be
// recognised without allowing arbitrary adapter-to-adapter imports.
func adapterGroup(importPath string) string {
	p := importPath
	if i := strings.Index(p, "internal/adapter/"); i >= 0 {
		rest := p[i+len("internal/adapter/"):]
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 {
			return parts[0] + "/" + parts[1]
		}
		if len(parts) == 1 {
			return parts[0]
		}
	}
	return ""
}

// isSharedLLM recognizes the deliberately-shared LLM adapter infrastructure that
// every adapter may depend on by design ([03 §3.6.3], [15 §3.14]): the
// vendor-neutral mechanics in adapter/llm/shared, and the single conformance
// suite in adapter/llm/conformance that every adapter passes. Both are shared by
// architectural intent, not adapter-to-adapter coupling — an adapter importing
// either does not reach ANOTHER provider's logic, which is what I2 forbids.
func isSharedLLM(importPath string) bool {
	return strings.Contains(importPath, "internal/adapter/llm/shared") ||
		strings.Contains(importPath, "internal/adapter/llm/conformance")
}

func permittedSharedPath(importPath string) bool {
	for k := range permittedShared {
		if strings.Contains(importPath, k) {
			return true
		}
	}
	return false
}

// violation returns the rule message for a single import edge, or "" if legal.
func violation(self layer, selfPath, ip string) string {
	target := classify(ip)
	if target == layerExternal || target == layerPlatform {
		return "" // stdlib, third-party, and permitted-shared are always allowed inward
	}

	switch self {
	case layerDomain:
		if target != layerDomain && !permittedSharedPath(ip) {
			return "domain may import only the standard library and permitted-shared packages ([03 §3.2.1])"
		}
	case layerApp:
		switch target {
		case layerAdapter:
			return "application must not import an adapter — only the composition root may ([03 §9.1])"
		case layerGen:
			return "application must not import generated code ([03 I13]); map wire types by hand in an adapter"
		}
	case layerAdapter:
		switch {
		case target == layerApp:
			// Inbound adapters legitimately call use cases ([03 §3.6.2]).
		case target == layerAdapter:
			if adapterGroup(selfPath) != adapterGroup(ip) && !isSharedLLM(ip) {
				return "adapters must not import each other, except adapter/llm/shared ([03 §3.6.3])"
			}
		}
	case layerPkg:
		if target != layerPkg && target != layerGen {
			return "pkg must not import internal packages (Go's own rule + [03 §3.3])"
		}
	}
	return ""
}

func run(pass *analysis.Pass) (any, error) {
	self := classify(pass.Pkg.Path())
	if self == layerExternal || self == layerRuntime {
		// The composition root may import anything ([03 §3.2]); external
		// packages are not ours to police.
		return nil, nil
	}

	for _, file := range pass.Files {
		for _, spec := range file.Imports {
			ip, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if v := violation(self, pass.Pkg.Path(), ip); v != "" {
				pass.Reportf(spec.Pos(), "illegal import %q: %s", ip, v)
			}
		}
	}
	return nil, nil
}
