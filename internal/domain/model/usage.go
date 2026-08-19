package model

import "github.com/airuntime/platform/internal/platform/money"

// UsageSource records whether token counts were measured from the provider's
// reported usage or estimated with a tokenizer ([14 §3.9], [23 I20]). Estimates
// MUST be labelled as estimates everywhere ([14 I8]) — a cost figure that mixes
// measured and estimated numbers without distinction is trusted and wrong, and
// invoice reconciliation ([23 §6]) is only possible if the estimated portion is
// identifiable.
type UsageSource string

const (
	// UsageMeasured means the provider reported these counts — always preferred.
	UsageMeasured UsageSource = "measured"
	// UsageEstimated means the counts were computed with the model's tokenizer
	// because the provider did not report them.
	UsageEstimated UsageSource = "estimated"
)

// Usage is the token accounting for one invocation ([14 §3.4, §3.9]). Counts are
// separated so a provider that distinguishes cached or reasoning tokens is
// represented faithfully, and priced correctly. Source labels the whole record.
type Usage struct {
	InputTokens     int
	OutputTokens    int
	CachedInputTokens int
	ReasoningTokens int
	Source          UsageSource
}

// IsEstimated reports whether these counts are estimated rather than measured
// ([14 I8]).
func (u Usage) IsEstimated() bool { return u.Source == UsageEstimated }

// TotalTokens is the sum of input and output tokens. Cached and reasoning tokens
// are subsets reported separately by some providers, not additional totals, so
// they are not added here — adding them would double-count.
func (u Usage) TotalTokens() int { return u.InputTokens + u.OutputTokens }

// Cost computes the monetary cost of this usage against a pricing revision ([14
// §3.9]). All arithmetic is exact integer money; the result records the pricing
// version used and inherits the usage's estimated/measured source, so a cost
// figure is always traceable and its confidence is never lost.
//
// Rates are per one million tokens; cost is (tokens × rate) / 1_000_000 in minor
// units, computed as tokens × rate then divided, so precision is lost only at
// the final sub-minor-unit rounding, which truncates toward zero (a cost is
// never rounded up against the tenant without measurement).
func (u Usage) Cost(p Pricing) (Cost, error) {
	// Non-cached input tokens are billed at the input rate; cached at the cached
	// rate where distinguished. CachedInputTokens is a subset of InputTokens.
	nonCachedInput := u.InputTokens - u.CachedInputTokens
	if nonCachedInput < 0 {
		nonCachedInput = 0
	}

	parts := []struct {
		tokens int
		rate   money.Amount
	}{
		{nonCachedInput, p.InputPerMillion},
		{u.OutputTokens, p.OutputPerMillion},
		{u.CachedInputTokens, p.CachedInputPerMillion},
		{u.ReasoningTokens, p.ReasoningPerMillion},
	}

	total := money.Zero(pricingCurrency(p))
	for _, part := range parts {
		if part.tokens == 0 || part.rate.IsZero() {
			continue
		}
		sub, err := perMillion(part.rate, part.tokens)
		if err != nil {
			return Cost{}, err
		}
		total, err = total.Add(sub)
		if err != nil {
			return Cost{}, err
		}
	}

	return Cost{
		Amount:         total,
		PricingVersion: p.Version,
		Estimated:      u.IsEstimated(),
	}, nil
}

// perMillion returns rate × tokens / 1_000_000 in exact minor units, truncating
// the final division toward zero.
func perMillion(rate money.Amount, tokens int) (money.Amount, error) {
	scaled, err := rate.Scale(int64(tokens))
	if err != nil {
		return money.Amount{}, err
	}
	// Divide minor units by one million; truncation toward zero is intentional.
	return money.New(scaled.Currency(), scaled.Minor()/1_000_000)
}

// pricingCurrency returns the currency the pricing is denominated in, derived
// from the first non-zero rate; falls back to the input rate's currency.
func pricingCurrency(p Pricing) string {
	for _, r := range []money.Amount{p.InputPerMillion, p.OutputPerMillion, p.CachedInputPerMillion, p.ReasoningPerMillion} {
		if r.Currency() != "" {
			return r.Currency()
		}
	}
	return ""
}

// Cost is a computed monetary cost with the pricing version that produced it and
// whether it derives from estimated usage ([14 §3.4, §3.9]). Carrying the
// version makes the figure reconcilable; carrying Estimated keeps a dashboard
// honest ([23 §6]).
type Cost struct {
	Amount         money.Amount
	PricingVersion string
	Estimated      bool
}
