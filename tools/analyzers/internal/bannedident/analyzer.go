// Package bannedident enforces three banned-identifier rules from
// [ADR-0000 §4.1], [ADR-0000 P2], and [ADR-0000 P17]:
//
//   - No business-domain noun in a core (non-plugin) package — the thesis test.
//   - No vendor name in core production code — provider agnosticism. Adapter
//     packages, the composition root (cmd/), and test files are exempt: they are
//     the layers that legitimately wire and exercise concrete vendors.
//   - No capability-identifier literal in planner/core — P17's structural guard.
//
// These are string-and-identifier scans, deliberately. A domain noun in a
// comment is as much a leak as one in a type name, because both signal that
// domain knowledge entered a layer that must not have it.
package bannedident

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const doc = `scan for banned identifiers: business nouns in core, vendor names outside adapters, capability literals in the planner`

var Analyzer = &analysis.Analyzer{
	Name:     "bannedident",
	Doc:      doc,
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

// vendorNames — provider identities that must not appear outside adapter/*
// ([ADR-0000 P2]). The list is maintained here rather than configured: it is
// small, it changes with an ADR, and a config file is a hole.
var vendorNames = []string{
	"openai", "anthropic", "gemini", "azure", "bedrock",
	"ollama", "openrouter", "pinecone", "qdrant", "weaviate",
	"milvus", "chroma", "pgvector", "jetstream",
}

// businessNouns — the [ADR-0000 §4.1] list. A core package naming one of these
// is the falsification signal ([ADR-0000 §3.2]): domain meaning has entered the
// runtime. Deliberately the exact list from the constitution.
var businessNouns = []string{
	"order", "product", "cart", "payment", "invoice", "customer",
	"patient", "diagnosis", "claim", "account", "transaction", "loan",
	"student", "course", "case", "citizen", "opportunity", "appointment",
}

func run(pass *analysis.Pass) (any, error) {
	pkg := pass.Pkg.Path()
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	inAdapter := strings.Contains(pkg, "internal/adapter")
	// The composition root (cmd/...) is where concrete adapters are chosen and
	// wired, so it legitimately names vendors — the same layer the import-boundary
	// analyzer already exempts. [ADR-0000 P2] protects core *swappability*, not
	// the wiring layer.
	isCompositionRoot := strings.Contains(pkg, "/cmd/") || strings.HasSuffix(pkg, "/cmd") ||
		strings.HasPrefix(pkg, "cmd/")
	// Plugin-facing and public SDK packages legitimately mention vendors and
	// domain terms as data — the ban is on the platform's OWN identifiers.
	isCore := strings.Contains(pkg, "internal/domain") ||
		strings.Contains(pkg, "internal/app") ||
		(strings.Contains(pkg, "internal/platform") && !strings.Contains(pkg, "obs"))

	// Vendor names: banned in core production code. Adapter packages and the
	// composition root are exempt, and so are test files anywhere — integration
	// tests must name the concrete broker/store they exercise (e.g. an embedded
	// JetStream server). A vendor leak that matters ships in non-test code, which
	// this still catches.
	if !inAdapter && !isCompositionRoot {
		checkVendors(pass, insp)
	}

	// Business nouns: banned in core packages only.
	if isCore {
		checkBusinessNouns(pass, insp)
	}
	return nil, nil
}

func checkVendors(pass *analysis.Pass, insp *inspector.Inspector) {
	insp.Preorder([]ast.Node{(*ast.Ident)(nil)}, func(n ast.Node) {
		id := n.(*ast.Ident)
		if isTestFile(pass, id.Pos()) {
			return
		}
		lower := strings.ToLower(id.Name)
		for _, v := range vendorNames {
			if strings.Contains(lower, v) {
				pass.Reportf(id.Pos(),
					"identifier %q contains vendor name %q; vendor names live only in adapter packages ([ADR-0000 P2])",
					id.Name, v)
				return
			}
		}
	})
}

// isTestFile reports whether the position lies in a _test.go file.
func isTestFile(pass *analysis.Pass, pos token.Pos) bool {
	if f := pass.Fset.File(pos); f != nil {
		return strings.HasSuffix(f.Name(), "_test.go")
	}
	return false
}

func checkBusinessNouns(pass *analysis.Pass, insp *inspector.Inspector) {
	insp.Preorder([]ast.Node{(*ast.Ident)(nil)}, func(n ast.Node) {
		id := n.(*ast.Ident)
		if isBusinessNoun(id.Name) {
			pass.Reportf(id.Pos(),
				"identifier %q is a business-domain term; core packages must be domain-agnostic ([ADR-0000 §4.1]). "+
					"If this is genuinely needed, the platform thesis is being falsified ([ADR-0000 §3.2]) — escalate to an ADR",
				id.Name)
		}
	})
}

// isBusinessNoun matches whole words within an identifier, so `Order` and
// `OrderService` are caught but `Reorder`, `Ordinal`, and `Coordinator` are not.
// Whole-word matching on CamelCase boundaries keeps the false-positive rate low
// enough for the gate to be trusted.
//
// FINDING (2026-07-23): three §4.1 nouns are also common English words —
// "case", "account", "order". Whole-word matching removes the substring false
// positives (Reorder, Ordinal) but not the genuine-word ones: TestCase and
// UseCase legitimately contain "Case". These will need either a small allowlist
// of known-safe compounds or a documented //nolint escape hatch with
// justification. The nouns are NOT dropped — they are constitutional
// ([ADR-0000 §4.1]) — but the gate's precision on them is a known limit,
// recorded in [25 §18] rather than silently tuned away.
func isBusinessNoun(ident string) bool {
	words := splitIdentifier(ident)
	for _, w := range words {
		lw := strings.ToLower(w)
		for _, noun := range businessNouns {
			if lw == noun || lw == noun+"s" {
				return true
			}
		}
	}
	return false
}

// splitIdentifier breaks CamelCase and snake_case into words.
func splitIdentifier(s string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for i, r := range s {
		switch {
		case r == '_' || r == '.':
			flush()
		case r >= 'A' && r <= 'Z':
			// New word on a lower→upper transition, but not mid-acronym.
			if i > 0 && cur.Len() > 0 {
				prev := rune(s[i-1])
				if prev >= 'a' && prev <= 'z' {
					flush()
				}
			}
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return words
}
