// Package tool is the platform's Tool contract domain ([09 §3.3], [09 §3.4],
// [ADR-0000 P22]).
//
// "A tool is not a plugin concept" ([09 §3.5]): a Tool is the universal
// execution abstraction — model calls, plugin actions, retrieval, memory
// operations, workflow primitives, and HTTP calls are ALL tools, declared
// through this one contract. This package models the CONTRACT only: what a
// tool declares about itself. Resolution (choosing a live implementation for
// a pinned capability, [09 §3.6]), the policy gate ([09 §3.8]), and dispatch
// are later increments layered on top of this shape.
//
// The Tool Registry this contract belongs to is DELIBERATELY SEPARATE from
// the Capability Registry ([09 §3.2], internal/domain/capability): capability
// resolution is a function of intent and authorization — stable and
// reproducible; tool resolution is a function of LIVE system state — health,
// load, cache warmth — which must never contaminate planning
// ([ADR-0000 P9]). This package therefore imports capability only for the
// Kind/SideEffectClass vocabulary and the `fulfils` reference — it holds no
// registry, no health signal, no ranking.
//
// Pure domain (L1): no I/O, no context, no clock.
package tool

import (
	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// ID identifies a tool implementation: "<source>.<name>@<version>"-shaped in
// practice, but this package treats it as an opaque identity — the exact
// namespacing scheme is the Tool Registry's concern (a later increment).
type ID string

func (i ID) String() string { return string(i) }

// Source is the closed set of tool origins ([09 §3.5]). "A tool is not a
// plugin concept" — Plugin is one of seven, not the default case.
type Source string

const (
	SourcePlugin    Source = "plugin"
	SourceModel     Source = "model"
	SourceRetrieval Source = "retrieval"
	SourceMemory    Source = "memory"
	SourceWorkflow  Source = "workflow"
	SourceHTTP      Source = "http"
	SourceComposed  Source = "composed"
)

func AllSources() []Source {
	return []Source{SourcePlugin, SourceModel, SourceRetrieval, SourceMemory, SourceWorkflow, SourceHTTP, SourceComposed}
}

func (s Source) valid() bool {
	for _, k := range AllSources() {
		if s == k {
			return true
		}
	}
	return false
}

// StreamingMode is the closed set governing a tool's result channel
// ([09 §3.12]).
type StreamingMode string

const (
	StreamingNone     StreamingMode = "none"
	StreamingChunks   StreamingMode = "chunks"
	StreamingProgress StreamingMode = "progress"
	StreamingBoth     StreamingMode = "both"
)

func (m StreamingMode) valid() bool {
	switch m {
	case StreamingNone, StreamingChunks, StreamingProgress, StreamingBoth:
		return true
	default:
		return false
	}
}

// ExecutionMode is the closed set from execution characteristics
// ([09 §3.4]). async-only tools force the run onto the durable workflow path.
type ExecutionMode string

const (
	ExecSync  ExecutionMode = "sync"
	ExecAsync ExecutionMode = "async"
	ExecBoth  ExecutionMode = "both"
)

func (m ExecutionMode) valid() bool {
	switch m {
	case ExecSync, ExecAsync, ExecBoth:
		return true
	default:
		return false
	}
}

// Determinism governs replay-safety in workflows and cache eligibility
// ([09 §3.4]).
type Determinism string

const (
	Deterministic    Determinism = "deterministic"
	NonDeterministic Determinism = "non_deterministic"
)

func (d Determinism) valid() bool {
	switch d {
	case Deterministic, NonDeterministic:
		return true
	default:
		return false
	}
}

// Cacheability is the closed set governing result caching ([09 §3.4],
// [09 §3.13]). Eligibility ALSO requires side_effect_class=read and
// determinism=deterministic — this value alone does not make a tool
// cacheable; CacheEligible() below is the single place that rule lives.
type Cacheability string

const (
	CacheNever           Cacheability = "never"
	CacheByArgs          Cacheability = "by_args"
	CacheByArgsAndWindow Cacheability = "by_args_and_window"
)

func (c Cacheability) valid() bool {
	switch c {
	case CacheNever, CacheByArgs, CacheByArgsAndWindow:
		return true
	default:
		return false
	}
}

// ConcurrencySafety governs whether chain steps may run in parallel and how
// the engine locks ([09 §3.4]).
type ConcurrencySafety string

const (
	ConcurrencyParallelSafe       ConcurrencySafety = "parallel_safe"
	ConcurrencySerializePerTenant ConcurrencySafety = "serialize_per_tenant"
	ConcurrencySerializePerArgKey ConcurrencySafety = "serialize_per_arg_key"
	ConcurrencyExclusive          ConcurrencySafety = "exclusive"
)

func (c ConcurrencySafety) valid() bool {
	switch c {
	case ConcurrencyParallelSafe, ConcurrencySerializePerTenant, ConcurrencySerializePerArgKey, ConcurrencyExclusive:
		return true
	default:
		return false
	}
}

// PartialFailure describes whether a failed invocation may have had partial
// effects ([09 §3.4]).
type PartialFailure string

const (
	FailureAtomic          PartialFailure = "atomic"
	FailurePartialPossible PartialFailure = "partial_possible"
)

func (p PartialFailure) valid() bool {
	switch p {
	case FailureAtomic, FailurePartialPossible:
		return true
	default:
		return false
	}
}

// CostBasis is the closed set of dimensions a tool's cost is measured against
// ([09 §3.3] cost_metadata).
type CostBasis string

const (
	CostBasisFixed   CostBasis = "fixed"
	CostBasisPerUnit CostBasis = "per_unit"
	CostBasisTokens  CostBasis = "tokens"
)

func (c CostBasis) valid() bool {
	switch c {
	case CostBasisFixed, CostBasisPerUnit, CostBasisTokens:
		return true
	default:
		return false
	}
}

// CostMetadata declares a tool's cost shape ([09 §3.3] declaration 7).
type CostMetadata struct {
	Basis CostBasis
	// FixedMicros / PerUnitMicros are mutually relevant per Basis (fixed uses
	// FixedMicros; per_unit and tokens use PerUnitMicros as the per-unit rate).
	// Both stored so a tool declaring a hybrid shape is representable; a
	// resolver decides which applies.
	FixedMicros   int64
	PerUnitMicros int64
	// Currency is an ISO 4217 code, or empty when Basis is tokens (a
	// currency-less unit, mirroring money.Amount's own currency-required rule
	// except where the basis is explicitly non-monetary).
	Currency string
}

// TimeoutPolicy declares dispatch timeout bounds ([09 §3.3] declaration 8).
// Enforced by the engine, never by the tool itself.
type TimeoutPolicy struct {
	DefaultMillis int64
	MaxMillis     int64
	// CallerMayExtend permits a caller to request a longer timeout up to
	// MaxMillis. False means DefaultMillis is fixed regardless of request.
	CallerMayExtend bool
}

// RetryPolicy declares retry shape ([09 §3.3] declaration 9). Constrained by
// Idempotent — the registry rejects a RetryPolicy with Attempts > 1 on a
// non-idempotent tool combined with PartialFailure=partial_possible ([09
// §3.4]'s "most dangerous combination"), enforced in New below.
type RetryPolicy struct {
	Attempts       int
	BackoffMillis  int64
	JitterFraction float64
	// RetryableClasses names the error classes eligible for retry — opaque
	// strings here (this package does not import the provider error taxonomy;
	// a resolver interprets these against whatever error classification the
	// invocation actually produced).
	RetryableClasses []string
}

// ExecutionCharacteristics describes runtime behavior ([09 §3.4]) — distinct
// from the interface contract because the execution engine reads these on
// every dispatch, not just at registration.
type ExecutionCharacteristics struct {
	Mode            ExecutionMode
	Determinism     Determinism
	Cacheability    Cacheability
	CacheTTLSeconds int64 // meaningful only when Cacheability != CacheNever
	Concurrency     ConcurrencySafety
	// Compensation is a capability requirement whose tool undoes this one —
	// expressed as a capability.Kind + tags, never a concrete tool ID, matching
	// the "requirement not identity" rule used throughout ([05 §3.2.2]).
	// Required for SideEffectClass=destructive tools used in durable workflows
	// ([07 I8]) — that cross-check is NOT enforced here (it needs the
	// workflow-durability context this package doesn't have) but the shape is
	// carried so a later increment can enforce it.
	HasCompensation  bool
	CompensationKind capability.Kind
	CompensationTags []string
	ReportsProgress  bool
	PartialFailure   PartialFailure
	// WarmupSlower marks a tool whose first invocation is materially slower —
	// affects ranking and timeout on cold instances (resolver concern, later).
	WarmupSlower bool
}

// ApprovalPolicy declares whether human approval gates execution
// ([09 §3.3] declaration 12, full mechanism [09 §3.9]). This package carries
// only the declaration; the approval WORKFLOW (suspension, digest binding,
// timeout-as-deny) is a later increment.
type ApprovalPolicy struct {
	Required bool
	// TimeoutSeconds: an expired approval denies ([09 I10]). Zero with
	// Required=true is invalid — New rejects it, since an unbounded approval
	// wait is not a valid declaration ([ADR-0000 P6] everything bounded).
	TimeoutSeconds int64
}

// Tool is one implementation's full self-declaration ([09 §3.3] — "A tool
// that does not declare all of the below is not registrable"). Immutable
// once constructed via New.
type Tool struct {
	id ID

	source Source

	// fulfils are the capability IDs this tool implements ([09 §3.3]
	// declaration 1). Plural: one tool MAY fulfil more than one capability
	// (e.g. a generic HTTP tool fulfilling several thin capability wrappers),
	// though the common case is one.
	fulfils []capability.ID

	inputSchema  []byte // opaque JSON Schema, as in capability.Descriptor
	outputSchema []byte

	// validationRules are opaque, engine-interpreted constraint expressions
	// beyond schema (cross-field, ranges, formats, mutual exclusion — [09
	// §3.3] declaration 4). Stored as opaque bytes for the same reason schemas
	// are: this package does not interpret them, only carries them.
	validationRules []byte

	idempotent      bool
	sideEffectClass capability.SideEffectClass

	cost    CostMetadata
	timeout TimeoutPolicy
	retry   RetryPolicy

	streaming StreamingMode

	exec ExecutionCharacteristics

	approval ApprovalPolicy
}

// Config is New's input.
type Config struct {
	ID     ID
	Source Source

	Fulfils []capability.ID

	InputSchema     []byte
	OutputSchema    []byte
	ValidationRules []byte

	Idempotent      bool
	SideEffectClass capability.SideEffectClass

	Cost    CostMetadata
	Timeout TimeoutPolicy
	Retry   RetryPolicy

	Streaming StreamingMode

	Execution ExecutionCharacteristics

	Approval ApprovalPolicy
}

// New constructs a Tool, enforcing every structural rule [09 §3.3]/[09 §3.4]
// states as mandatory. "A tool that does not declare all of the below is not
// registrable" — every field below is checked, not defaulted silently.
func New(cfg Config) (Tool, error) {
	if cfg.ID == "" {
		return Tool{}, perr.New(perr.Invalid, "TOOL_ID_REQUIRED")
	}
	if !cfg.Source.valid() {
		return Tool{}, perr.New(perr.Invalid, "TOOL_SOURCE_UNKNOWN", perr.P("id", cfg.ID.String()))
	}
	if len(cfg.Fulfils) == 0 {
		return Tool{}, perr.New(perr.Invalid, "TOOL_FULFILS_REQUIRED", perr.P("id", cfg.ID.String()))
	}
	// Schema declaration is not optional and not inferred ([09 §3.3]): "A tool
	// whose output_schema is any cannot have its results validated... The
	// registry rejects it." Applied here as non-empty bytes; DIALECT validity
	// is a later, registration-time concern (schema bytes stay opaque, exactly
	// as capability.Descriptor's).
	if len(cfg.InputSchema) == 0 {
		return Tool{}, perr.New(perr.Invalid, "TOOL_INPUT_SCHEMA_REQUIRED", perr.P("id", cfg.ID.String()))
	}
	if len(cfg.OutputSchema) == 0 {
		return Tool{}, perr.New(perr.Invalid, "TOOL_OUTPUT_SCHEMA_REQUIRED", perr.P("id", cfg.ID.String()))
	}
	if !sideEffectValid(cfg.SideEffectClass) {
		return Tool{}, perr.New(perr.Invalid, "TOOL_SIDE_EFFECT_CLASS_UNKNOWN", perr.P("id", cfg.ID.String()))
	}
	if !cfg.Streaming.valid() {
		return Tool{}, perr.New(perr.Invalid, "TOOL_STREAMING_MODE_UNKNOWN", perr.P("id", cfg.ID.String()))
	}
	if err := validateCost(cfg.ID, cfg.Cost); err != nil {
		return Tool{}, err
	}
	if err := validateTimeout(cfg.ID, cfg.Timeout); err != nil {
		return Tool{}, err
	}
	if err := validateRetry(cfg.ID, cfg.Retry, cfg.Idempotent); err != nil {
		return Tool{}, err
	}
	if err := validateExecution(cfg.ID, cfg.Execution); err != nil {
		return Tool{}, err
	}
	// The most dangerous declaration combination ([09 §3.4]): a tool that may
	// have half-executed and cannot be safely retried. Required to declare
	// compensation, not merely permitted — an undeclared-compensation tool in
	// this shape is rejected at construction rather than discovered at
	// failure time.
	if cfg.Execution.PartialFailure == FailurePartialPossible && !cfg.Idempotent && !cfg.Execution.HasCompensation {
		return Tool{}, perr.New(perr.Invalid, "TOOL_PARTIAL_FAILURE_NON_IDEMPOTENT_NO_COMPENSATION",
			perr.P("id", cfg.ID.String()))
	}
	if err := validateApproval(cfg.ID, cfg.Approval); err != nil {
		return Tool{}, err
	}
	// Caching eligibility declared consistently: Cacheability != never implies
	// the tool's OWN declarations must actually make it eligible (read +
	// deterministic), or the declaration is self-contradictory ([09 §3.13]
	// "Eligible only when all hold").
	if cfg.Execution.Cacheability != CacheNever {
		if cfg.SideEffectClass != capability.EffectRead || cfg.Execution.Determinism != Deterministic {
			return Tool{}, perr.New(perr.Invalid, "TOOL_CACHEABILITY_INCONSISTENT",
				perr.P("id", cfg.ID.String()),
				perr.I("side_effect_class", string(cfg.SideEffectClass)),
				perr.I("determinism", string(cfg.Execution.Determinism)))
		}
	}

	return Tool{
		id: cfg.ID, source: cfg.Source,
		fulfils:         cloneCapIDs(cfg.Fulfils),
		inputSchema:     cloneBytes(cfg.InputSchema),
		outputSchema:    cloneBytes(cfg.OutputSchema),
		validationRules: cloneBytes(cfg.ValidationRules),
		idempotent:      cfg.Idempotent,
		sideEffectClass: cfg.SideEffectClass,
		cost:            cfg.Cost,
		timeout:         cfg.Timeout,
		retry:           cloneRetry(cfg.Retry),
		streaming:       cfg.Streaming,
		exec:            cloneExecution(cfg.Execution),
		approval:        cfg.Approval,
	}, nil
}

func sideEffectValid(c capability.SideEffectClass) bool {
	switch c {
	case capability.EffectRead, capability.EffectWrite, capability.EffectDestructive, capability.EffectExternal:
		return true
	default:
		return false
	}
}

func validateCost(id ID, c CostMetadata) error {
	if !c.Basis.valid() {
		return perr.New(perr.Invalid, "TOOL_COST_BASIS_UNKNOWN", perr.P("id", id.String()))
	}
	if c.FixedMicros < 0 || c.PerUnitMicros < 0 {
		return perr.New(perr.Invalid, "TOOL_COST_NEGATIVE", perr.P("id", id.String()))
	}
	if c.Basis != CostBasisTokens && c.Currency == "" && (c.FixedMicros > 0 || c.PerUnitMicros > 0) {
		return perr.New(perr.Invalid, "TOOL_COST_CURRENCY_REQUIRED", perr.P("id", id.String()))
	}
	return nil
}

// validateTimeout enforces [ADR-0000 P6] "everything bounded": a zero
// DefaultMillis or a Default exceeding Max is a declaration error, not
// something the engine should silently correct — see [09 §3.3] declaration 8
// "Enforced by the engine, never by the tool alone", which presumes the
// declaration itself is coherent.
func validateTimeout(id ID, t TimeoutPolicy) error {
	if t.DefaultMillis <= 0 {
		return perr.New(perr.Invalid, "TOOL_TIMEOUT_DEFAULT_REQUIRED", perr.P("id", id.String()))
	}
	if t.MaxMillis > 0 && t.DefaultMillis > t.MaxMillis {
		return perr.New(perr.Invalid, "TOOL_TIMEOUT_DEFAULT_EXCEEDS_MAX", perr.P("id", id.String()))
	}
	return nil
}

// validateRetry enforces "constrained by idempotent" ([09 §3.3] declaration
// 9): more than one attempt on a non-idempotent tool is a declaration error,
// not merely inadvisable — "Non-idempotent tools are never auto-retried after
// dispatch" ([09 §3.3] declaration 5) is stated as an engine invariant, so a
// retry policy claiming otherwise is inadmissible at registration.
func validateRetry(id ID, r RetryPolicy, idempotent bool) error {
	if r.Attempts < 0 {
		return perr.New(perr.Invalid, "TOOL_RETRY_ATTEMPTS_NEGATIVE", perr.P("id", id.String()))
	}
	if r.Attempts > 1 && !idempotent {
		return perr.New(perr.Invalid, "TOOL_RETRY_ATTEMPTS_ON_NON_IDEMPOTENT", perr.P("id", id.String()))
	}
	if r.JitterFraction < 0 || r.JitterFraction > 1 {
		return perr.New(perr.Invalid, "TOOL_RETRY_JITTER_OUT_OF_RANGE", perr.P("id", id.String()))
	}
	return nil
}

func validateExecution(id ID, e ExecutionCharacteristics) error {
	if !e.Mode.valid() {
		return perr.New(perr.Invalid, "TOOL_EXECUTION_MODE_UNKNOWN", perr.P("id", id.String()))
	}
	if !e.Determinism.valid() {
		return perr.New(perr.Invalid, "TOOL_DETERMINISM_UNKNOWN", perr.P("id", id.String()))
	}
	if !e.Cacheability.valid() {
		return perr.New(perr.Invalid, "TOOL_CACHEABILITY_UNKNOWN", perr.P("id", id.String()))
	}
	if !e.Concurrency.valid() {
		return perr.New(perr.Invalid, "TOOL_CONCURRENCY_SAFETY_UNKNOWN", perr.P("id", id.String()))
	}
	if !e.PartialFailure.valid() {
		return perr.New(perr.Invalid, "TOOL_PARTIAL_FAILURE_UNKNOWN", perr.P("id", id.String()))
	}
	if e.CacheTTLSeconds < 0 {
		return perr.New(perr.Invalid, "TOOL_CACHE_TTL_NEGATIVE", perr.P("id", id.String()))
	}
	return nil
}

// validateApproval enforces [ADR-0000 P6]: a required approval must carry a
// bound, mirroring [09 I10] "An expired approval MUST deny" — a policy that
// never expires cannot deny on expiry.
func validateApproval(id ID, a ApprovalPolicy) error {
	if a.Required && a.TimeoutSeconds <= 0 {
		return perr.New(perr.Invalid, "TOOL_APPROVAL_TIMEOUT_REQUIRED", perr.P("id", id.String()))
	}
	return nil
}

// --- accessors ---

func (t Tool) ID() ID                                      { return t.id }
func (t Tool) Source() Source                              { return t.source }
func (t Tool) Idempotent() bool                            { return t.idempotent }
func (t Tool) SideEffectClass() capability.SideEffectClass { return t.sideEffectClass }
func (t Tool) Streaming() StreamingMode                    { return t.streaming }
func (t Tool) Cost() CostMetadata                          { return t.cost }
func (t Tool) Timeout() TimeoutPolicy                      { return t.timeout }
func (t Tool) Approval() ApprovalPolicy                    { return t.approval }
func (t Tool) Execution() ExecutionCharacteristics         { return cloneExecution(t.exec) }
func (t Tool) Retry() RetryPolicy                          { return cloneRetry(t.retry) }

func (t Tool) Fulfils() []capability.ID {
	out := make([]capability.ID, len(t.fulfils))
	copy(out, t.fulfils)
	return out
}

// FulfilsCapability reports whether this tool declares it implements the
// given capability ID — a pure membership check, no registry involved.
func (t Tool) FulfilsCapability(id capability.ID) bool {
	for _, c := range t.fulfils {
		if c == id {
			return true
		}
	}
	return false
}

func (t Tool) InputSchema() []byte     { return cloneBytes(t.inputSchema) }
func (t Tool) OutputSchema() []byte    { return cloneBytes(t.outputSchema) }
func (t Tool) ValidationRules() []byte { return cloneBytes(t.validationRules) }

// CacheEligible reports whether this tool's declarations make it a caching
// candidate at all ([09 §3.13] "Eligible only when all hold": read,
// deterministic, cacheability != never). This is a STRUCTURAL check only —
// tenant policy may still forbid caching entirely, which this package cannot
// know.
func (t Tool) CacheEligible() bool {
	return t.sideEffectClass == capability.EffectRead &&
		t.exec.Determinism == Deterministic &&
		t.exec.Cacheability != CacheNever
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func cloneCapIDs(ids []capability.ID) []capability.ID {
	if ids == nil {
		return nil
	}
	out := make([]capability.ID, len(ids))
	copy(out, ids)
	return out
}

func cloneRetry(r RetryPolicy) RetryPolicy {
	cp := r
	if r.RetryableClasses != nil {
		cp.RetryableClasses = make([]string, len(r.RetryableClasses))
		copy(cp.RetryableClasses, r.RetryableClasses)
	}
	return cp
}

func cloneExecution(e ExecutionCharacteristics) ExecutionCharacteristics {
	cp := e
	if e.CompensationTags != nil {
		cp.CompensationTags = make([]string, len(e.CompensationTags))
		copy(cp.CompensationTags, e.CompensationTags)
	}
	return cp
}
