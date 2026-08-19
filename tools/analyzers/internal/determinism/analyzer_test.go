package determinism_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"airlint/internal/determinism"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), determinism.Analyzer, "internal/app/dec")
}
