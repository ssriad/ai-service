package errconstruct_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"airlint/internal/errconstruct"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), errconstruct.Analyzer, "internal/app/svc")
}
