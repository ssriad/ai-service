package tool

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func validConfig() Config {
	return Config{
		ID:              "crm.send_email.v1",
		Source:          SourcePlugin,
		Fulfils:         []capability.ID{"crm.send_email"},
		InputSchema:     []byte(`{"type":"object"}`),
		OutputSchema:    []byte(`{"type":"object"}`),
		Idempotent:      false,
		SideEffectClass: capability.EffectExternal,
		Cost:            CostMetadata{Basis: CostBasisFixed, FixedMicros: 100, Currency: "USD"},
		Timeout:         TimeoutPolicy{DefaultMillis: 5000, MaxMillis: 10000},
		Retry:           RetryPolicy{Attempts: 1},
		Streaming:       StreamingNone,
		Execution: ExecutionCharacteristics{
			Mode: ExecSync, Determinism: NonDeterministic,
			Cacheability: CacheNever, Concurrency: ConcurrencyParallelSafe,
			PartialFailure: FailureAtomic,
		},
		Approval: ApprovalPolicy{Required: false},
	}
}

func TestNew_ValidConfigSucceeds(t *testing.T) {
	tl, err := New(validConfig())
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if tl.ID() != "crm.send_email.v1" || tl.Source() != SourcePlugin {
		t.Fatal("fields not populated")
	}
	if !tl.FulfilsCapability("crm.send_email") {
		t.Fatal("FulfilsCapability should report true for a declared capability")
	}
	if tl.FulfilsCapability("something.else") {
		t.Fatal("FulfilsCapability should report false for an undeclared capability")
	}
}

func TestNew_RequiredDeclarations(t *testing.T) {
	table := []struct {
		name string
		mut  func(*Config)
		code string
	}{
		{"missing_id", func(c *Config) { c.ID = "" }, "TOOL_ID_REQUIRED"},
		{"unknown_source", func(c *Config) { c.Source = "bogus" }, "TOOL_SOURCE_UNKNOWN"},
		{"missing_fulfils", func(c *Config) { c.Fulfils = nil }, "TOOL_FULFILS_REQUIRED"},
		{"missing_input_schema", func(c *Config) { c.InputSchema = nil }, "TOOL_INPUT_SCHEMA_REQUIRED"},
		{"missing_output_schema", func(c *Config) { c.OutputSchema = nil }, "TOOL_OUTPUT_SCHEMA_REQUIRED"},
		{"unknown_side_effect", func(c *Config) { c.SideEffectClass = "bogus" }, "TOOL_SIDE_EFFECT_CLASS_UNKNOWN"},
		{"unknown_streaming", func(c *Config) { c.Streaming = "bogus" }, "TOOL_STREAMING_MODE_UNKNOWN"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mut(&cfg)
			_, err := New(cfg)
			if err == nil {
				t.Fatal("expected rejection")
			}
			if code := perr.AsError(err).Code(); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

// --- "A tool that does not declare all of the below is not registrable" —
// every closed-set field must be validated, not merely accepted silently. ---

func TestNew_ExecutionCharacteristicsValidated(t *testing.T) {
	table := []struct {
		name string
		mut  func(*ExecutionCharacteristics)
		code string
	}{
		{"unknown_mode", func(e *ExecutionCharacteristics) { e.Mode = "bogus" }, "TOOL_EXECUTION_MODE_UNKNOWN"},
		{"unknown_determinism", func(e *ExecutionCharacteristics) { e.Determinism = "bogus" }, "TOOL_DETERMINISM_UNKNOWN"},
		{"unknown_cacheability", func(e *ExecutionCharacteristics) { e.Cacheability = "bogus" }, "TOOL_CACHEABILITY_UNKNOWN"},
		{"unknown_concurrency", func(e *ExecutionCharacteristics) { e.Concurrency = "bogus" }, "TOOL_CONCURRENCY_SAFETY_UNKNOWN"},
		{"unknown_partial_failure", func(e *ExecutionCharacteristics) { e.PartialFailure = "bogus" }, "TOOL_PARTIAL_FAILURE_UNKNOWN"},
		{"negative_ttl", func(e *ExecutionCharacteristics) { e.CacheTTLSeconds = -1 }, "TOOL_CACHE_TTL_NEGATIVE"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mut(&cfg.Execution)
			_, err := New(cfg)
			if err == nil || perr.AsError(err).Code() != tc.code {
				t.Fatalf("expected %q, got %v", tc.code, err)
			}
		})
	}
}

// --- The most dangerous combination [09 §3.4] names explicitly ---

func TestNew_PartialFailureNonIdempotentRequiresCompensation(t *testing.T) {
	cfg := validConfig()
	cfg.Idempotent = false
	cfg.Execution.PartialFailure = FailurePartialPossible
	cfg.Execution.HasCompensation = false

	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_PARTIAL_FAILURE_NON_IDEMPOTENT_NO_COMPENSATION" {
		t.Fatalf("expected the dangerous-combination rejection, got %v", err)
	}

	// With compensation declared, it is admissible.
	cfg.Execution.HasCompensation = true
	cfg.Execution.CompensationKind = capability.KindTool
	if _, err := New(cfg); err != nil {
		t.Fatalf("partial_possible + non-idempotent + compensation should be admissible: %v", err)
	}

	// Idempotent tools never hit this rule regardless of compensation.
	cfg2 := validConfig()
	cfg2.Idempotent = true
	cfg2.Execution.PartialFailure = FailurePartialPossible
	cfg2.Execution.HasCompensation = false
	if _, err := New(cfg2); err != nil {
		t.Fatalf("idempotent tools should not require compensation: %v", err)
	}
}

// --- Retry is constrained by idempotency ---

func TestNew_RetryConstrainedByIdempotency(t *testing.T) {
	cfg := validConfig()
	cfg.Idempotent = false
	cfg.Retry.Attempts = 3
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_RETRY_ATTEMPTS_ON_NON_IDEMPOTENT" {
		t.Fatalf("expected retry-on-non-idempotent rejection, got %v", err)
	}

	cfg.Idempotent = true
	if _, err := New(cfg); err != nil {
		t.Fatalf("multi-attempt retry on an idempotent tool should be admissible: %v", err)
	}

	// A single attempt is always fine, idempotent or not.
	cfg2 := validConfig()
	cfg2.Idempotent = false
	cfg2.Retry.Attempts = 1
	if _, err := New(cfg2); err != nil {
		t.Fatalf("attempts=1 on non-idempotent should be admissible: %v", err)
	}
}

func TestNew_RetryJitterBounded(t *testing.T) {
	cfg := validConfig()
	cfg.Retry.JitterFraction = 1.5
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_RETRY_JITTER_OUT_OF_RANGE" {
		t.Fatalf("expected jitter-out-of-range rejection, got %v", err)
	}
}

// --- Timeout: [ADR-0000 P6] everything bounded ---

func TestNew_TimeoutRequiredAndBounded(t *testing.T) {
	cfg := validConfig()
	cfg.Timeout.DefaultMillis = 0
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_TIMEOUT_DEFAULT_REQUIRED" {
		t.Fatalf("expected default-timeout-required rejection, got %v", err)
	}

	cfg = validConfig()
	cfg.Timeout.DefaultMillis = 20000
	cfg.Timeout.MaxMillis = 10000
	_, err = New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_TIMEOUT_DEFAULT_EXCEEDS_MAX" {
		t.Fatalf("expected default-exceeds-max rejection, got %v", err)
	}
}

// --- Approval: [09 I10] "An expired approval MUST deny" needs a bound ---

func TestNew_RequiredApprovalNeedsTimeout(t *testing.T) {
	cfg := validConfig()
	cfg.Approval = ApprovalPolicy{Required: true, TimeoutSeconds: 0}
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_APPROVAL_TIMEOUT_REQUIRED" {
		t.Fatalf("expected approval-timeout-required rejection, got %v", err)
	}

	cfg.Approval.TimeoutSeconds = 86400
	if _, err := New(cfg); err != nil {
		t.Fatalf("a bounded required approval should be admissible: %v", err)
	}
}

// --- Cost basis / currency ---

func TestNew_CostValidation(t *testing.T) {
	cfg := validConfig()
	cfg.Cost.Basis = "bogus"
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_COST_BASIS_UNKNOWN" {
		t.Fatalf("expected cost-basis-unknown rejection, got %v", err)
	}

	cfg = validConfig()
	cfg.Cost.FixedMicros = -1
	_, err = New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_COST_NEGATIVE" {
		t.Fatalf("expected cost-negative rejection, got %v", err)
	}

	cfg = validConfig()
	cfg.Cost = CostMetadata{Basis: CostBasisFixed, FixedMicros: 100, Currency: ""}
	_, err = New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_COST_CURRENCY_REQUIRED" {
		t.Fatalf("expected currency-required rejection, got %v", err)
	}

	// Tokens basis doesn't need a currency.
	cfg = validConfig()
	cfg.Cost = CostMetadata{Basis: CostBasisTokens, PerUnitMicros: 5}
	if _, err := New(cfg); err != nil {
		t.Fatalf("tokens basis should not require a currency: %v", err)
	}

	// Zero cost never requires a currency, regardless of basis.
	cfg = validConfig()
	cfg.Cost = CostMetadata{Basis: CostBasisFixed}
	if _, err := New(cfg); err != nil {
		t.Fatalf("zero cost should not require a currency: %v", err)
	}
}

// --- Cacheability consistency ([09 §3.13] "Eligible only when ALL hold") ---

func TestNew_CacheabilityMustBeConsistentWithDeclarations(t *testing.T) {
	cfg := validConfig()
	cfg.SideEffectClass = capability.EffectWrite // not read
	cfg.Execution.Determinism = Deterministic
	cfg.Execution.Cacheability = CacheByArgs
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_CACHEABILITY_INCONSISTENT" {
		t.Fatalf("expected cacheability-inconsistent rejection (write+cacheable), got %v", err)
	}

	cfg = validConfig()
	cfg.SideEffectClass = capability.EffectRead
	cfg.Execution.Determinism = NonDeterministic // not deterministic
	cfg.Execution.Cacheability = CacheByArgs
	_, err = New(cfg)
	if err == nil || perr.AsError(err).Code() != "TOOL_CACHEABILITY_INCONSISTENT" {
		t.Fatalf("expected cacheability-inconsistent rejection (non-deterministic+cacheable), got %v", err)
	}

	// The consistent case is admissible and CacheEligible reports true.
	cfg = validConfig()
	cfg.SideEffectClass = capability.EffectRead
	cfg.Execution.Determinism = Deterministic
	cfg.Execution.Cacheability = CacheByArgs
	tl, err := New(cfg)
	if err != nil {
		t.Fatalf("read+deterministic+cacheable should be admissible: %v", err)
	}
	if !tl.CacheEligible() {
		t.Fatal("CacheEligible() should report true for a read+deterministic+cacheable tool")
	}
}

func TestCacheEligible_NeverCacheabilityIsIneligibleEvenIfReadDeterministic(t *testing.T) {
	cfg := validConfig()
	cfg.SideEffectClass = capability.EffectRead
	cfg.Execution.Determinism = Deterministic
	cfg.Execution.Cacheability = CacheNever
	tl, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if tl.CacheEligible() {
		t.Fatal("Cacheability=never must never be eligible regardless of other fields")
	}
}

// --- Immutability ---

func TestTool_ImmutableAgainstInputMutation(t *testing.T) {
	fulfils := []capability.ID{"a", "b"}
	cfg := validConfig()
	cfg.Fulfils = fulfils
	tl, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fulfils[0] = "MUTATED"
	if got := tl.Fulfils(); got[0] != "a" {
		t.Fatalf("tool's fulfils mutated via caller's input slice: %v", got)
	}
}

func TestTool_ExecutionCharacteristicsCopied(t *testing.T) {
	cfg := validConfig()
	cfg.Execution.CompensationTags = []string{"x"}
	tl, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := tl.Execution()
	got.CompensationTags[0] = "MUTATED"
	if again := tl.Execution(); again.CompensationTags[0] != "x" {
		t.Fatalf("execution characteristics mutated via a returned value: %v", again)
	}
}

// --- Closed-set totality ---

func TestAllSources_MatchesSevenToolSources(t *testing.T) {
	// [09 §3.5]: seven tool sources listed.
	if got := len(AllSources()); got != 7 {
		t.Fatalf("AllSources() has %d entries, want 7 per [09 §3.5]", got)
	}
}
