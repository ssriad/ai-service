package importboundary_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"airlint/internal/importboundary"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), importboundary.Analyzer,
		"internal/domain/exec",
		"internal/app/plan",
		"internal/adapter/vector/pgvector",
		"internal/adapter/llm/openai",
	)
}
