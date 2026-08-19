// Command airlint runs the platform's custom static analyzers ([25 §18]).
//
// These enforce THIS platform's rules — the ones Go's own tooling does not
// know about. Under generated implementation they are the primary review
// mechanism ([ARCHITECTURE-REVIEW §7.1a]): the reviewer checks judgement, the
// analyzers check conformance. A P1 deliverable, blocking before the first
// generated component merges ([25 I10]).
package main

import (
	"golang.org/x/tools/go/analysis/multichecker"

	"airlint/internal/bannedident"
	"airlint/internal/determinism"
	"airlint/internal/errconstruct"
	"airlint/internal/execctxsig"
	"airlint/internal/importboundary"
)

func main() {
	multichecker.Main(
		execctxsig.Analyzer,     // ADR-0000 P18 — the ExecutionContext signature
		importboundary.Analyzer, // 03 §9.1 — the dependency rule
		bannedident.Analyzer,    // ADR-0000 P2, P17, §4.1 — vendor, domain, capability
		determinism.Analyzer,    // ADR-0000 P9 — replay safety
		errconstruct.Analyzer,   // ADR-0037 — structured errors
	)
}
