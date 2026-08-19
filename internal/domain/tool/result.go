package tool

import perr "github.com/airuntime/platform/internal/platform/errors"

// Result is a tool invocation's normalized envelope ([09 §3.11]
// "Results are normalized into a common envelope: payload, provenance,
// timing, cost, truncation flag, warnings"). Immutable once constructed.
type Result struct {
	payload []byte

	toolID               ID
	occurredAtUnixMillis int64
	durationMillis       int64
	costMicros           int64

	truncated bool
	// reference is set when Truncated (or when the payload exceeded the
	// size limit and was stored by reference, [09 §3.11] "Larger results
	// are stored in object storage and passed by reference") — an opaque
	// locator this package does not interpret; the object-storage adapter
	// that wrote it is the only thing that resolves it back to bytes.
	reference string

	warnings []string
}

// ResultConfig is NewResult's input.
type ResultConfig struct {
	Payload              []byte
	ToolID               ID
	OccurredAtUnixMillis int64
	DurationMillis       int64
	CostMicros           int64
	Truncated            bool
	Reference            string
	Warnings             []string
}

// MaxInlinePayloadBytes is [09 §3.11]'s default size bound: "Bounded
// (default 4 MiB). Larger results are stored in object storage and passed
// by reference." A payload at or under this bound is carried inline; over
// it, NewResult requires Reference to be set (the caller — a later
// increment's object-storage adapter — already wrote it) and Payload must
// be empty, since carrying both would leave two disagreeing sources of
// truth for the same result.
const MaxInlinePayloadBytes = 4 * 1024 * 1024

// NewResult constructs a Result, enforcing [09 §3.11]'s structural rules.
func NewResult(cfg ResultConfig) (Result, error) {
	if cfg.ToolID == "" {
		return Result{}, perr.New(perr.Invalid, "TOOL_RESULT_TOOL_ID_REQUIRED")
	}
	if cfg.DurationMillis < 0 {
		return Result{}, perr.New(perr.Invalid, "TOOL_RESULT_DURATION_NEGATIVE", perr.P("tool_id", cfg.ToolID.String()))
	}
	if cfg.CostMicros < 0 {
		return Result{}, perr.New(perr.Invalid, "TOOL_RESULT_COST_NEGATIVE", perr.P("tool_id", cfg.ToolID.String()))
	}
	if len(cfg.Payload) > MaxInlinePayloadBytes {
		return Result{}, perr.New(perr.Invalid, "TOOL_RESULT_PAYLOAD_EXCEEDS_INLINE_LIMIT", perr.P("tool_id", cfg.ToolID.String()))
	}
	if cfg.Reference != "" && len(cfg.Payload) > 0 {
		return Result{}, perr.New(perr.Invalid, "TOOL_RESULT_PAYLOAD_AND_REFERENCE_BOTH_SET", perr.P("tool_id", cfg.ToolID.String()))
	}
	// Truncated REQUIRES a reference: [09 §3.11] "the full result remains
	// retrievable by reference" — a truncated result with nowhere to
	// retrieve the full version from would silently discard data.
	if cfg.Truncated && cfg.Reference == "" {
		return Result{}, perr.New(perr.Invalid, "TOOL_RESULT_TRUNCATED_WITHOUT_REFERENCE", perr.P("tool_id", cfg.ToolID.String()))
	}
	return Result{
		payload: cloneBytes(cfg.Payload), toolID: cfg.ToolID,
		occurredAtUnixMillis: cfg.OccurredAtUnixMillis, durationMillis: cfg.DurationMillis, costMicros: cfg.CostMicros,
		truncated: cfg.Truncated, reference: cfg.Reference, warnings: cloneStringSlice(cfg.Warnings),
	}, nil
}

func (r Result) Payload() []byte             { return cloneBytes(r.payload) }
func (r Result) ToolID() ID                  { return r.toolID }
func (r Result) OccurredAtUnixMillis() int64 { return r.occurredAtUnixMillis }
func (r Result) DurationMillis() int64       { return r.durationMillis }
func (r Result) CostMicros() int64           { return r.costMicros }
func (r Result) Truncated() bool             { return r.truncated }
func (r Result) Reference() string           { return r.reference }
func (r Result) Warnings() []string          { return cloneStringSlice(r.warnings) }

// ByReference reports whether the payload lives in object storage rather
// than inline — either because it was truncated, or because it exceeded
// the inline size limit at construction time.
func (r Result) ByReference() bool { return r.reference != "" }

func cloneStringSlice(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

// FailureCategory is the closed set a failed tool's structured error
// carries ([09 §3.11] "A failed tool yields a structured error the model
// can reason about: category, whether retry may help, and what to
// change. Never a stack trace, never internal detail" — [18 §3]).
type FailureCategory string

const (
	FailureInvalidArguments FailureCategory = "invalid_arguments"
	FailurePolicyDenied     FailureCategory = "policy_denied"
	FailureUnhealthy        FailureCategory = "unhealthy"
	FailureTimeout          FailureCategory = "timeout"
	FailureUnknownEffect    FailureCategory = "unknown_effect"
	FailureOutputInvalid    FailureCategory = "output_invalid"
	FailureBudgetExhausted  FailureCategory = "budget_exhausted"
)

// Failure is a failed invocation's structured, model-facing error — never
// free text, never a stack trace or internal detail, matching [18 §3]'s
// content-leakage discipline the same way policygate.DenyReason does.
type Failure struct {
	Category     FailureCategory
	RetryMayHelp bool
	// Detail is a short, stable, content-free elaboration — e.g. which
	// field, for invalid_arguments — never prose describing internals.
	Detail string
}
