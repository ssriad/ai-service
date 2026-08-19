package bannedident_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"airlint/internal/bannedident"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), bannedident.Analyzer,
		"internal/domain/execution", "internal/adapter/llm/openai", "internal/app/orch",
		"cmd/relayd", "internal/runtime/relaywire")
}
