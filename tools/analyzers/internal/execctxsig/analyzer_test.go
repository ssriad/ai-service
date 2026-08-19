package execctxsig_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"airlint/internal/execctxsig"
)

// TestAnalyzer answers [25] Q1: can the two-parameter convention be enforced
// mechanically across interface embedding and generics?
//
// The testdata deliberately includes both, because those are the two cases the
// open question doubted. If this passes, [ADR-0000 P18] is machine-enforceable
// and four dependent documents keep their guarantees.
func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), execctxsig.Analyzer, "internal/app/sample")
}
