package model

import (
	"testing"

	"github.com/airuntime/platform/internal/platform/money"
)

func usd(minor int64) money.Amount {
	a, _ := money.New("USD", minor)
	return a
}

func TestUsage_EstimatedLabelling(t *testing.T) {
	measured := Usage{InputTokens: 10, OutputTokens: 20, Source: UsageMeasured}
	if measured.IsEstimated() {
		t.Fatal("measured usage reported as estimated")
	}
	est := Usage{InputTokens: 10, Source: UsageEstimated}
	if !est.IsEstimated() {
		t.Fatal("estimated usage not labelled")
	}
}

func TestUsage_TotalTokensExcludesSubsets(t *testing.T) {
	// Cached and reasoning are subsets/separate, not added into the total.
	u := Usage{InputTokens: 100, OutputTokens: 50, CachedInputTokens: 40, ReasoningTokens: 30}
	if u.TotalTokens() != 150 {
		t.Fatalf("total = %d, want 150", u.TotalTokens())
	}
}

// Cost is computed exactly from per-million rates, carries the pricing version,
// and inherits the usage's estimated flag.
func TestUsage_Cost(t *testing.T) {
	pricing := Pricing{
		Version:               "2026-07",
		InputPerMillion:       usd(300), // $3.00 per 1M input tokens (in cents)
		OutputPerMillion:      usd(1500),
		CachedInputPerMillion: usd(30),
		ReasoningPerMillion:   usd(1500),
	}
	// 1,000,000 input (200k cached), 500,000 output, 100,000 reasoning.
	u := Usage{
		InputTokens:       1_000_000,
		CachedInputTokens: 200_000,
		OutputTokens:      500_000,
		ReasoningTokens:   100_000,
		Source:            UsageMeasured,
	}
	cost, err := u.Cost(pricing)
	if err != nil {
		t.Fatal(err)
	}
	// non-cached input: 800k * 300 / 1e6 = 240
	// cached input:     200k * 30  / 1e6 = 6
	// output:           500k * 1500/ 1e6 = 750
	// reasoning:        100k * 1500/ 1e6 = 150
	// total = 1146 cents
	if cost.Amount.Minor() != 1146 {
		t.Fatalf("cost = %d cents, want 1146", cost.Amount.Minor())
	}
	if cost.PricingVersion != "2026-07" {
		t.Fatalf("pricing version = %q", cost.PricingVersion)
	}
	if cost.Estimated {
		t.Fatal("measured usage produced an estimated cost")
	}
}

func TestUsage_Cost_InheritsEstimatedFlag(t *testing.T) {
	pricing := Pricing{Version: "v1", InputPerMillion: usd(300)}
	u := Usage{InputTokens: 1_000_000, Source: UsageEstimated}
	cost, err := u.Cost(pricing)
	if err != nil {
		t.Fatal(err)
	}
	if !cost.Estimated {
		t.Fatal("estimated usage must produce an estimated cost ([14 I8])")
	}
}

// Zero rates contribute nothing; a provider not distinguishing cached/reasoning
// simply leaves those rates zero and they are skipped.
func TestUsage_Cost_ZeroRatesSkipped(t *testing.T) {
	pricing := Pricing{Version: "v1", InputPerMillion: usd(300), OutputPerMillion: usd(600)}
	u := Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, ReasoningTokens: 5000, Source: UsageMeasured}
	cost, err := u.Cost(pricing)
	if err != nil {
		t.Fatal(err)
	}
	// 300 + 600, reasoning rate zero so ignored.
	if cost.Amount.Minor() != 900 {
		t.Fatalf("cost = %d, want 900", cost.Amount.Minor())
	}
}

// Cost truncates toward zero at the sub-minor-unit boundary — never rounds up
// against the tenant.
func TestUsage_Cost_TruncatesTowardZero(t *testing.T) {
	pricing := Pricing{Version: "v1", InputPerMillion: usd(300)}
	// 1 token * 300 / 1e6 = 0.0003 cents -> truncates to 0.
	u := Usage{InputTokens: 1, Source: UsageMeasured}
	cost, err := u.Cost(pricing)
	if err != nil {
		t.Fatal(err)
	}
	if cost.Amount.Minor() != 0 {
		t.Fatalf("sub-unit cost = %d, want 0 (truncated)", cost.Amount.Minor())
	}
}

// Determinism: the same usage and pricing always produce the same cost.
func TestUsage_Cost_Deterministic(t *testing.T) {
	pricing := Pricing{Version: "v1", InputPerMillion: usd(333), OutputPerMillion: usd(777)}
	u := Usage{InputTokens: 123_456, OutputTokens: 654_321, Source: UsageMeasured}
	first, _ := u.Cost(pricing)
	for i := 0; i < 100; i++ {
		got, _ := u.Cost(pricing)
		if !got.Amount.Equal(first.Amount) {
			t.Fatal("non-deterministic cost computation")
		}
	}
}
