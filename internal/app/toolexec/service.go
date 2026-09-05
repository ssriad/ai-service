// Package toolexec is the application service for tool dispatch ([09 §3.6],
// [09 §3.10], [09 §3.11]) — the "Execution engine" in [09 §3.6.1]'s
// sequence diagram. It resolves a pinned CapabilityBinding to a live tool,
// validates arguments, evaluates the policy gate, dispatches, and
// normalizes the result — the same architectural role the M3 gateway's
// Router plays for model calls, and deliberately mirrors that package's
// shape (a resolve→validate→dispatch→fallback pipeline with typed,
// audited outcomes at every step) since the two problems are structurally
// the same.
//
// L2 application layer: no I/O, no vendor SDKs. Argument validation is
// delegated to an injected port (this package does not import
// internal/adapter/toolexec's JSON Schema library directly — the same
// boundary the M3 gateway drew between itself and its provider adapters).
package toolexec

import (
	"context"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/policygate"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/toolreg"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ArgumentValidator is the port to the concrete JSON Schema validation
// adapter ([09 §3.10.1]). A PORT, not a direct import of
// internal/adapter/toolexec, so this package stays free of the JSON Schema
// library and testable with a fake — the exact boundary discipline
// internal/app/gateway drew around every provider adapter in M3.
type ArgumentValidator interface {
	Validate(arguments, schema, validationRules []byte) (ValidationOutcome, error)
}

// ValidationOutcome mirrors internal/adapter/toolexec.ValidationOutcome's
// shape — declared here, at the port boundary, rather than importing the
// adapter's type directly ([03 §9.1]: app must not import adapter).
type ValidationOutcome struct {
	Arguments  []byte
	Violations []FieldViolation
}

type FieldViolation struct {
	Field  string
	Reason string
}

// ToolRegistrySource supplies the current Tool Registry snapshot, scoped
// exactly like CapabilityRegistrySource in app/pluginhost.
type ToolRegistrySource interface {
	Snapshot() toolreg.Registry
}

// Dispatcher performs one bound, out-of-process tool call — the seam this
// package calls through rather than knowing about gRPC, HTTP, or any other
// transport. A plugin-sourced tool's Dispatcher implementation wraps
// ports.PluginInstancePort.Invoke; other tool sources ([09 §3.5]: model,
// retrieval, memory, workflow, HTTP, composed) get their own
// implementations, none of which this package needs to know about.
type Dispatcher interface {
	Dispatch(ctx context.Context, ec *execctx.ExecutionContext, toolID tool.ID, arguments []byte) ([]byte, error)
}

// Service dispatches capability invocations.
type Service struct {
	toolRegistry ToolRegistrySource
	validator    ArgumentValidator
	dispatcher   Dispatcher
	obs          obs.Facilities
}

// New constructs the service.
func New(toolRegistry ToolRegistrySource, validator ArgumentValidator, dispatcher Dispatcher, o obs.Facilities) (*Service, error) {
	if toolRegistry == nil {
		return nil, perr.New(perr.Invalid, "TOOLEXEC_TOOL_REGISTRY_REQUIRED")
	}
	if validator == nil {
		return nil, perr.New(perr.Invalid, "TOOLEXEC_VALIDATOR_REQUIRED")
	}
	if dispatcher == nil {
		return nil, perr.New(perr.Invalid, "TOOLEXEC_DISPATCHER_REQUIRED")
	}
	return &Service{toolRegistry: toolRegistry, validator: validator, dispatcher: dispatcher, obs: o}, nil
}

// InvokeRequest is one capability invocation's input.
type InvokeRequest struct {
	CapabilityID capability.ID
	// Descriptor is the SAME capability's descriptor, already resolved by
	// the caller at Capability Resolution time ([06] stage 5, [09 §3.2]
	// "capabilityID is the PINNED capability from planning-time Capability
	// Resolution... Tool Resolution: execution time") — this package does
	// not re-resolve it. Descriptor.ID() MUST equal CapabilityID; this is
	// the policy gate's Authorization-stage source of truth ([09 §3.8]
	// "Verified claims + capability required_scopes").
	Descriptor capability.Descriptor
	Arguments  []byte
	// RemainingCostMicros / RemainingDeadlineMs are the tool-registry
	// resolution's live-signal inputs ([09 §3.6.1] steps 3-4) — caller
	// supplied, matching toolreg's own "never reads live state itself"
	// discipline.
	RemainingCostMicros int64
	RemainingDeadlineMs int64
}

// InvokeOutcome is Invoke's total result: either a normalized tool.Result
// on success, or a structured tool.Failure — never both, and Invoke never
// returns a bare Go error for a tool-level failure (only for a platform
// precondition, e.g. no dependency configured). This mirrors
// policygate.Decision's own "total, typed decision" shape.
type InvokeOutcome struct {
	Result  tool.Result
	Failure tool.Failure
	Failed  bool
}

// Invoke implements [09 §3.6.1]'s full sequence: resolve → validate
// arguments → evaluate policy → dispatch → validate output. Fallback
// across tool implementations follows [09 §3.6.2]'s three constraints
// exactly: never retry a non-idempotent tool after dispatch, never fall
// back across side-effect classes, every fallback is observed.
func (s *Service) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req InvokeRequest) (InvokeOutcome, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "toolexec.Invoke")
	defer span.End()

	// The policy gate's Authorization stage cannot evaluate required_scopes
	// against a descriptor that does not match the capability being
	// invoked — a caller bug, not a tool-level failure, so it fails the
	// same way every other platform precondition in this method does
	// ([ADR-0000 P8] fail closed).
	if req.Descriptor.ID() != req.CapabilityID {
		return InvokeOutcome{}, perr.New(perr.Invalid, "TOOLEXEC_DESCRIPTOR_MISMATCH")
	}

	cond := toolreg.RuntimeConditions{RemainingCostMicros: req.RemainingCostMicros, RemainingDeadlineMs: req.RemainingDeadlineMs}
	resolution := s.toolRegistry.Snapshot().Resolve(req.CapabilityID, cond)

	s.obs.Log.Info(ctx, ec, "toolexec.resolved",
		obs.F("candidate_count", itoa(len(resolution.Candidates))),
		obs.F("rejected_count", itoa(len(resolution.Rejected))))

	if len(resolution.Candidates) == 0 {
		return InvokeOutcome{}, perr.New(perr.FailedPrecondition, "TOOLEXEC_NO_TOOL_SATISFIES_CAPABILITY")
	}

	var lastOutcome InvokeOutcome
	var attempted bool
	var firstSideEffect capability.SideEffectClass
	for i, candidate := range resolution.Candidates {
		t := candidate.Tool

		if i == 0 {
			firstSideEffect = t.SideEffectClass()
		} else {
			// [09 §3.6.2] constraint 2: "Never fall back across side-effect
			// classes."
			if t.SideEffectClass() != firstSideEffect {
				s.observeFallbackTerminal(ctx, ec, "side_effect_class_mismatch")
				continue // this candidate is skipped, NOT a terminal outcome — a
				// later candidate in the ranked set may still share the first
				// side-effect class.
			}
			s.observeFallback(ctx, ec, t.ID())
		}

		outcome, dispatched, err := s.attempt(ctx, ec, req.Descriptor, t, req.Arguments)
		if err != nil {
			return InvokeOutcome{}, err // platform precondition, not a tool failure
		}
		attempted = true
		if !outcome.Failed {
			return outcome, nil
		}
		lastOutcome = outcome

		// [09 §3.6.2] constraint 1: "Never fall back after a non-idempotent
		// tool has been dispatched. The first tool may have had an effect."
		if dispatched && !t.Idempotent() {
			s.observeFallbackTerminal(ctx, ec, "non_idempotent_dispatched")
			break
		}
		if !outcome.Failure.RetryMayHelp {
			s.observeFallbackTerminal(ctx, ec, "not_retryable")
			break
		}
		if i+1 >= len(resolution.Candidates) {
			s.observeFallbackTerminal(ctx, ec, "candidates_exhausted")
		}
	}
	if !attempted {
		// Every candidate was skipped on side-effect-class mismatch — no
		// attempt ever ran, which is distinct from "every attempt failed."
		return InvokeOutcome{}, perr.New(perr.FailedPrecondition, "TOOLEXEC_NO_COMPATIBLE_TOOL_SIDE_EFFECT_CLASS")
	}
	return lastOutcome, nil
}

// attempt runs validate→policy→dispatch→output-validate for ONE candidate
// tool. dispatched=true once the Dispatcher was actually called — the
// signal withFallback needs to enforce [09 §3.6.2] constraint 1, since a
// failure BEFORE dispatch (validation, policy) never had an effect and is
// always eligible to try the next candidate regardless of idempotency
// ([09 §3.10.3] "idempotent: false, failure before dispatch... Yes — no
// effect occurred").
func (s *Service) attempt(ctx context.Context, ec *execctx.ExecutionContext, d capability.Descriptor, t tool.Tool, arguments []byte) (InvokeOutcome, bool, error) {
	// --- Argument validation ([09 §3.10.1], BEFORE policy) ---
	validated, err := s.validator.Validate(arguments, t.InputSchema(), t.ValidationRules())
	if err != nil {
		return InvokeOutcome{}, false, err
	}
	if len(validated.Violations) > 0 {
		s.observeInvocationFailure(ctx, ec, t.ID(), tool.FailureInvalidArguments)
		return InvokeOutcome{Failed: true, Failure: tool.Failure{
			Category: tool.FailureInvalidArguments, RetryMayHelp: true,
			Detail: validated.Violations[0].Field,
		}}, false, nil
	}

	// --- Policy gate ([09 §3.8], [09 §3.6.1] "validate arguments precedes
	// policy evaluation") --- RequiredScopes and RequiresApproval come from
	// the capability's OWN declaration ([09 §3.8] "Authorization | Verified
	// claims + capability required_scopes"), not caller-invented values;
	// every other stage's live signal (limits, budget, argument safety,
	// compliance) is not yet wired here — a later increment's concern,
	// left at its zero-value ("pass") rather than guessed.
	decision := policygate.Evaluate(policygate.InputFromDescriptorAndTool(d, t, ec.Principal().Scopes))
	switch decision.Overall() {
	case policygate.OutcomeDeny:
		s.observeInvocationFailure(ctx, ec, t.ID(), tool.FailurePolicyDenied)
		return InvokeOutcome{Failed: true, Failure: tool.Failure{
			Category: tool.FailurePolicyDenied, RetryMayHelp: false,
		}}, false, nil
	case policygate.OutcomeRequireApproval:
		// Approval is a SEPARATE, later-increment workflow ([09 §3.9]) this
		// package does not itself drive — surfaced as a typed failure so the
		// caller (a later Stage Runner increment) can route it into the
		// approval flow rather than this package inventing suspension logic.
		return InvokeOutcome{Failed: true, Failure: tool.Failure{
			Category: tool.FailurePolicyDenied, RetryMayHelp: false, Detail: "requires_approval",
		}}, false, nil
	}

	// --- Dispatch ([09 §3.10.2] timeout, [09 §3.10.3] retry are the
	// Dispatcher/caller's concern below this call) ---
	result, err := s.dispatcher.Dispatch(ctx, ec, t.ID(), validated.Arguments)
	if err != nil {
		category, retryable := classifyDispatchError(err)
		s.observeInvocationFailure(ctx, ec, t.ID(), category)
		return InvokeOutcome{Failed: true, Failure: tool.Failure{Category: category, RetryMayHelp: retryable}}, true, nil
	}

	// --- Output validation ([09 §3.11] "A violation is a tool failure, not
	// a warning") ---
	outValidated, err := s.validator.Validate(result, t.OutputSchema(), nil)
	if err != nil {
		return InvokeOutcome{}, true, err
	}
	if len(outValidated.Violations) > 0 {
		s.observeInvocationFailure(ctx, ec, t.ID(), tool.FailureOutputInvalid)
		return InvokeOutcome{Failed: true, Failure: tool.Failure{
			Category: tool.FailureOutputInvalid, RetryMayHelp: false,
		}}, true, nil
	}

	toolResult, err := tool.NewResult(tool.ResultConfig{
		Payload: result, ToolID: t.ID(),
		OccurredAtUnixMillis: ec.Clock().Now().UnixMilli(),
	})
	if err != nil {
		return InvokeOutcome{}, true, err
	}
	s.obs.Log.Info(ctx, ec, "toolexec.invoked", obs.F("tool_id", t.ID().String()))
	s.obs.Meter.Count("toolexec_invocation_total", obs.F("outcome", "success"))
	return InvokeOutcome{Result: toolResult}, true, nil
}

// classifyDispatchError maps a Dispatcher error to [09 §3.10.3]'s
// retry-eligibility rules. This function does NOT distinguish
// before-dispatch from after-dispatch failure — that distinction is
// already resolved by the "dispatched" return value in attempt, which
// gates whether withFallback tries a non-idempotent tool's failure at all.
// classifyDispatchError instead answers a narrower question: given a
// dispatch error occurred, does its CLASS suggest retrying might help.
func classifyDispatchError(err error) (tool.FailureCategory, bool) {
	e := perr.AsError(err)
	switch e.Class() {
	case perr.DeadlineExceeded:
		return tool.FailureTimeout, false // [09 §3.10.3]: a timeout's effect is unknown; never auto-retry
	case perr.ResourceExhausted, perr.Overloaded, perr.Unavailable:
		return tool.FailureUnhealthy, true
	case perr.Cancelled:
		return tool.FailureUnknownEffect, false
	default:
		return tool.FailureUnknownEffect, false
	}
}

func (s *Service) observeInvocationFailure(ctx context.Context, ec *execctx.ExecutionContext, id tool.ID, category tool.FailureCategory) {
	s.obs.Log.Info(ctx, ec, "toolexec.invocation_failed", obs.F("tool_id", id.String()), obs.F("category", string(category)))
	s.obs.Meter.Count("toolexec_invocation_total", obs.F("outcome", "failed"), obs.F("category", string(category)))
}

// observeFallback records [09 §3.6.2] constraint 3: "Every fallback emits
// an event (tool.fallback) and is recorded on the invocation." Event-bus
// emission itself (ports.EventSink) is deferred — this records the
// observability signal; a later increment wires the actual event.
func (s *Service) observeFallback(ctx context.Context, ec *execctx.ExecutionContext, toID tool.ID) {
	s.obs.Log.Info(ctx, ec, "toolexec.fallback", obs.F("to_tool_id", toID.String()))
	s.obs.Meter.Count("toolexec_fallback_total")
}

func (s *Service) observeFallbackTerminal(ctx context.Context, ec *execctx.ExecutionContext, reason string) {
	s.obs.Log.Info(ctx, ec, "toolexec.fallback_terminal", obs.F("reason", reason))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
