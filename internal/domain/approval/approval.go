// Package approval is the Human-in-the-Loop protocol domain ([09 §3.9],
// [ADR-0020]): pause, approval, rejection, timeout, and resume for tools
// whose ApprovalPolicy requires it ([09 §3.3] declaration 12).
//
// "The argument digest is the security-critical detail... This is the one
// part of the HITL protocol where an implementation shortcut produces a
// real vulnerability" ([09 §3.9.1]). This package's entire reason to exist
// as pure domain, rather than being folded into policygate, is to make that
// binding a type-level guarantee: an Approval cannot be constructed without
// a digest, and Consume (the only way to spend an approval) re-verifies the
// digest against the arguments actually being dispatched, every time.
//
// Pure domain (L1): no I/O, no context. Hashing (crypto/sha256) is a stdlib
// pure function, not I/O, so it is used directly here — matching how M3's
// gateway response cache hashes a request inside internal/app/gateway
// (also determinism-enforced) without needing a platform port for it.
package approval

import (
	"crypto/sha256"
	"encoding/hex"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

// ArgumentDigest is a SHA-256 hex digest binding an approval to exactly the
// arguments it was requested against ([09 §3.9.1] "Binding: SHA-256 of
// canonicalized arguments").
//
// DELIBERATE CHOICE, stated because it deviates from "canonicalized": this
// package hashes the RAW argument bytes exactly as they were validated
// against the tool's input_schema — NOT a re-serialized/re-canonicalized
// JSON form. Re-canonicalizing (sorting keys, normalizing numbers) would
// require this domain package to parse and re-encode JSON, which risks the
// exact vulnerability the digest exists to prevent: a re-encoding step that
// produces different bytes for what a human reads as "the same arguments"
// (e.g. trailing zeros in a decimal, unicode normalization) would let the
// SAME approval cover two byte-distinct payloads. Hashing the literal bytes
// the approver was shown and the literal bytes later dispatched is the only
// binding with no re-interpretation step in between — the caller (a later
// increment's invocation path) is responsible for presenting and dispatching
// the IDENTICAL byte sequence, not this package.
type ArgumentDigest string

// DigestArguments computes the binding digest over raw argument bytes.
func DigestArguments(args []byte) ArgumentDigest {
	sum := sha256.Sum256(args)
	return ArgumentDigest(hex.EncodeToString(sum[:]))
}

// State is the closed HITL state machine ([09 §3.9.1] diagram).
type State string

const (
	StatePolicyEvaluated  State = "policy_evaluated"
	StateAwaitingApproval State = "awaiting_approval"
	StateApproved         State = "approved"
	StateRejected         State = "rejected"
	StateTimedOut         State = "timed_out"
	StateCancelled        State = "cancelled"
	StateInvalidated      State = "invalidated"
	StateExecuting        State = "executing"
)

// legalTransitions encodes the diagram as data, same discipline as
// capreg's lifecycle table ([ADR-0000 P9] — no map, ordered, checkable).
type transitionRow struct {
	from State
	to   []State
}

func legalTransitions() []transitionRow {
	return []transitionRow{
		{StatePolicyEvaluated, []State{StateAwaitingApproval, StateExecuting}},
		{StateAwaitingApproval, []State{StateApproved, StateRejected, StateTimedOut, StateCancelled, StateInvalidated}},
		{StateApproved, []State{StateExecuting}},
		{StateRejected, nil},
		{StateTimedOut, nil},
		{StateCancelled, nil},
		{StateInvalidated, nil},
		{StateExecuting, nil},
	}
}

// CanTransition reports whether the HITL state machine permits from → to.
func CanTransition(from, to State) bool {
	for _, row := range legalTransitions() {
		if row.from == from {
			for _, allowed := range row.to {
				if allowed == to {
					return true
				}
			}
			return false
		}
	}
	return false
}

func transition(current, to State) error {
	if !CanTransition(current, to) {
		return perr.New(perr.FailedPrecondition, "APPROVAL_ILLEGAL_TRANSITION",
			perr.P("from", string(current)), perr.P("to", string(to)))
	}
	return nil
}

// Terminal reports whether this state accepts no further transition
// ([09 §3.9.1] diagram: Executing/Rejected/TimedOut/Cancelled/Invalidated
// all point to "[*]").
func (s State) Terminal() bool {
	return s == StateExecuting || s == StateRejected || s == StateTimedOut ||
		s == StateCancelled || s == StateInvalidated
}

// Binding identifies exactly what an approval covers ([09 §3.9.1]
// "(run, step, tool@version, SHA-256 of canonicalized arguments)"). Every
// field is part of the identity — two requests differing in ANY field are
// different approvals, never interchangeable.
type Binding struct {
	RunID  string
	StepID string
	ToolID string // "tool@version" as one opaque string, matching [09 §3.7.1]'s pinning convention
	Digest ArgumentDigest
}

func (b Binding) validate() error {
	if b.RunID == "" {
		return perr.New(perr.Invalid, "APPROVAL_RUN_ID_REQUIRED")
	}
	if b.StepID == "" {
		return perr.New(perr.Invalid, "APPROVAL_STEP_ID_REQUIRED", perr.P("run_id", b.RunID))
	}
	if b.ToolID == "" {
		return perr.New(perr.Invalid, "APPROVAL_TOOL_ID_REQUIRED", perr.P("run_id", b.RunID), perr.P("step_id", b.StepID))
	}
	if b.Digest == "" {
		return perr.New(perr.Invalid, "APPROVAL_DIGEST_REQUIRED", perr.P("run_id", b.RunID), perr.P("step_id", b.StepID))
	}
	return nil
}

// Request is what is emitted and exposed for a human to act on
// ([09 §3.9.1] "Approval request... Carries: capability, tool, argument
// digest, human-readable summary, side-effect class, cost estimate,
// deadline"). Summary is human-readable free text — the ONE place in this
// package (and, by [09 §3.9.2]'s explicit statement, in the whole HITL
// protocol) free text is legitimate, because it is shown to a human
// deciding, not fed back into the model as a denial reason ([09 §3.8]
// property 3's constraint governs THAT surface, not this one).
type Request struct {
	Binding            Binding
	CapabilityID       string
	SideEffectClass    string
	Summary            string
	CostEstimateMicros int64
	// DeadlineUnixMillis is a caller-supplied instant, not computed here —
	// this package reads no clock ([25 §9]); the caller (an app-layer
	// scheduler with access to clock.Clock) decides "24h from now" and
	// passes the resulting instant.
	DeadlineUnixMillis int64
}

func (r Request) validate() error {
	if err := r.Binding.validate(); err != nil {
		return err
	}
	if r.CapabilityID == "" {
		return perr.New(perr.Invalid, "APPROVAL_CAPABILITY_ID_REQUIRED", perr.P("run_id", r.Binding.RunID))
	}
	if r.Summary == "" {
		return perr.New(perr.Invalid, "APPROVAL_SUMMARY_REQUIRED", perr.P("run_id", r.Binding.RunID))
	}
	if r.CostEstimateMicros < 0 {
		return perr.New(perr.Invalid, "APPROVAL_COST_ESTIMATE_NEGATIVE", perr.P("run_id", r.Binding.RunID))
	}
	// [ADR-0000 P6] everything bounded — an approval with no deadline could
	// suspend a run indefinitely; [09 §3.9.1] default is 24h but the BOUND
	// itself (not its default value) is what this package enforces.
	if r.DeadlineUnixMillis <= 0 {
		return perr.New(perr.Invalid, "APPROVAL_DEADLINE_REQUIRED", perr.P("run_id", r.Binding.RunID))
	}
	return nil
}

// Approval is one HITL request's full lifecycle record. Immutable once
// constructed; every mutator returns a new value ([ADR-0000 P9], same
// discipline as capreg.PluginVersion).
type Approval struct {
	request Request
	state   State
	// approver is set only once Approved/Rejected — the identity the
	// CONSUMING APPLICATION asserted ([09 §3.9.1] "Who approves: the
	// consuming application decides... asserts the approver's identity
	// back"). This package never resolves or validates identity itself
	// ([09 §3.9.2] "It has no user model").
	approver string
}

// Request begins the protocol at AwaitingApproval — the state a
// PolicyEvaluated invocation transitions to once policygate.Evaluate
// returns RequireApproval ([09 §3.9.1] diagram
// "PolicyEvaluated --> AwaitingApproval: requires_approval"). This package
// does not model PolicyEvaluated as a state an Approval value passes
// through — that transition happens in the CALLER (between policygate and
// this package), so an Approval value's own lifecycle begins where it
// becomes this package's responsibility: the moment a human must act.
func NewRequest(req Request) (Approval, error) {
	if err := req.validate(); err != nil {
		return Approval{}, err
	}
	return Approval{request: req, state: StateAwaitingApproval}, nil
}

func (a Approval) State() State     { return a.state }
func (a Approval) Request() Request { return a.request }
func (a Approval) Approver() string { return a.approver }

// Approve records a human decision to allow — "approver decides, args
// digest matches" per the diagram's own edge label. The digest match is NOT
// re-checked here (Approve records the decision against the digest the
// Request was already bound to at construction); Consume, below, is where
// the digest is re-verified against what is about to be dispatched — that
// separation matters because the vulnerability [09 §3.9.1] names is a
// REPLAY at dispatch time, not a mismatch at decision time.
func (a Approval) Approve(approver string) (Approval, error) {
	if err := transition(a.state, StateApproved); err != nil {
		return a, err
	}
	if approver == "" {
		return a, perr.New(perr.Invalid, "APPROVAL_APPROVER_REQUIRED", perr.P("run_id", a.request.Binding.RunID))
	}
	a.state = StateApproved
	a.approver = approver
	return a, nil
}

// Reject records a human decision to decline — "Terminal for that step. The
// plan may replan around it or fail" ([09 §3.9.1]).
func (a Approval) Reject(approver string) (Approval, error) {
	if err := transition(a.state, StateRejected); err != nil {
		return a, err
	}
	if approver == "" {
		return a, perr.New(perr.Invalid, "APPROVAL_APPROVER_REQUIRED", perr.P("run_id", a.request.Binding.RunID))
	}
	a.state = StateRejected
	a.approver = approver
	return a, nil
}

// TimeOut records that the approval deadline passed with no decision —
// "On expiry: deny" ([09 §3.9.1], [ADR-0000 P8] fail closed). now is
// caller-supplied (this package reads no clock); the caller compares it
// against Request().DeadlineUnixMillis before calling TimeOut — this
// package only enforces that the RESULT is a legal transition, not the
// comparison itself, so it never needs to know what "now" means.
func (a Approval) TimeOut() (Approval, error) {
	if err := transition(a.state, StateTimedOut); err != nil {
		return a, err
	}
	a.state = StateTimedOut
	return a, nil
}

// Cancel records that the run itself was cancelled while awaiting approval.
func (a Approval) Cancel() (Approval, error) {
	if err := transition(a.state, StateCancelled); err != nil {
		return a, err
	}
	a.state = StateCancelled
	return a, nil
}

// Invalidate records that context materially changed since the request was
// made — "grants revoked, budget exhausted, tool retired" ([09 §3.9.1]) —
// so a PENDING approval is invalidated rather than honoured. reason is a
// stable code for audit; this package does not interpret it.
func (a Approval) Invalidate(reason string) (Approval, error) {
	if err := transition(a.state, StateInvalidated); err != nil {
		return a, err
	}
	if reason == "" {
		return a, perr.New(perr.Invalid, "APPROVAL_INVALIDATION_REASON_REQUIRED", perr.P("run_id", a.request.Binding.RunID))
	}
	a.state = StateInvalidated
	return a, nil
}

// Consume spends an Approved approval against the arguments about to be
// DISPATCHED, re-verifying the digest — "Arguments cannot change after
// approval" ([09 §3.9.1]), enforced here as the ONE place an approval is
// actually used. dispatchArgs are the raw bytes about to be sent to the
// tool; if they hash to anything other than the bound digest, Consume
// refuses — this is the check [09 §3.9.1] calls "the one part of the HITL
// protocol where an implementation shortcut produces a real vulnerability,"
// made impossible to skip because Consume is the ONLY legal path to
// StateExecuting from StateApproved.
func (a Approval) Consume(dispatchArgs []byte) (Approval, error) {
	if err := transition(a.state, StateExecuting); err != nil {
		return a, err
	}
	if DigestArguments(dispatchArgs) != a.request.Binding.Digest {
		// A digest mismatch at consume time is exactly the replay [09 §3.9.1]
		// warns about ("an approval for 'transfer 100' could be replayed
		// against 'transfer 100000'") — it is NOT the same failure as an
		// illegal state transition, so it gets its own code even though the
		// caller-visible effect (refusal to execute) is similar.
		return a, perr.New(perr.FailedPrecondition, "APPROVAL_ARGUMENT_DIGEST_MISMATCH",
			perr.P("run_id", a.request.Binding.RunID), perr.P("step_id", a.request.Binding.StepID))
	}
	a.state = StateExecuting
	return a, nil
}
