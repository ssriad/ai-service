// This file is Approval's JSON wire codec — the shape persisted in
// workflow_waits.detail for kind='wait_approval' ([07 §3.12]) and read
// back by the Workflow Engine's executor on resume. Decoding routes
// through NewRequest/Approve/Reject/etc. (the validating constructors and
// mutators), never through a raw struct literal, so a decoded Approval is
// held to the exact same state-machine legality this package's own
// callers are — mirroring internal/domain/workflow/codec.go's identical
// discipline for Definition.
package approval

import (
	"encoding/json"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

type requestWire struct {
	RunID              string `json:"run_id"`
	StepID             string `json:"step_id"`
	ToolID             string `json:"tool_id"`
	Digest             string `json:"digest"`
	CapabilityID       string `json:"capability_id"`
	SideEffectClass    string `json:"side_effect_class"`
	Summary            string `json:"summary"`
	CostEstimateMicros int64  `json:"cost_estimate_micros"`
	DeadlineUnixMillis int64  `json:"deadline_unix_millis"`
}

type approvalWire struct {
	Request  requestWire `json:"request"`
	State    State       `json:"state"`
	Approver string      `json:"approver,omitempty"`
}

// EncodeApproval renders a as the JSON stored in workflow_waits.detail.
func EncodeApproval(a Approval) ([]byte, error) {
	req := a.Request()
	return json.Marshal(approvalWire{
		Request: requestWire{
			RunID: req.Binding.RunID, StepID: req.Binding.StepID, ToolID: req.Binding.ToolID,
			Digest: string(req.Binding.Digest), CapabilityID: req.CapabilityID,
			SideEffectClass: req.SideEffectClass, Summary: req.Summary,
			CostEstimateMicros: req.CostEstimateMicros, DeadlineUnixMillis: req.DeadlineUnixMillis,
		},
		State: a.State(), Approver: a.Approver(),
	})
}

// DecodeApproval parses workflow_waits.detail back into an Approval,
// reconstructing it via NewRequest (always legal — every Request is
// constructed at AwaitingApproval) and then replaying whichever single
// terminal-or-pending transition the wire state records, so a decoded
// value can never carry an illegal (request, state) combination that
// NewRequest plus one mutator call would reject.
func DecodeApproval(data []byte) (Approval, error) {
	var w approvalWire
	if err := json.Unmarshal(data, &w); err != nil {
		return Approval{}, perr.New(perr.Internal, "APPROVAL_DECODE_FAILED")
	}
	req := Request{
		Binding: Binding{
			RunID: w.Request.RunID, StepID: w.Request.StepID, ToolID: w.Request.ToolID,
			Digest: ArgumentDigest(w.Request.Digest),
		},
		CapabilityID: w.Request.CapabilityID, SideEffectClass: w.Request.SideEffectClass,
		Summary: w.Request.Summary, CostEstimateMicros: w.Request.CostEstimateMicros,
		DeadlineUnixMillis: w.Request.DeadlineUnixMillis,
	}
	a, err := NewRequest(req)
	if err != nil {
		return Approval{}, err
	}
	switch w.State {
	case StateAwaitingApproval:
		return a, nil
	case StateApproved:
		return a.Approve(w.Approver)
	case StateRejected:
		return a.Reject(w.Approver)
	case StateTimedOut:
		return a.TimeOut()
	case StateCancelled:
		return a.Cancel()
	case StateInvalidated:
		// Invalidate requires a reason this wire shape does not separately
		// carry; Approver doubles as the reason string here since neither
		// field is meaningful for an Invalidated approval otherwise, and
		// Invalidate rejects an empty string the same way a missing reason
		// would be rejected on first construction.
		return a.Invalidate(w.Approver)
	default:
		// StateExecuting is deliberately NOT reconstructable here: it is
		// the state Consume produces at the moment of actual capability
		// dispatch (re-verifying the digest against the bytes about to be
		// sent, [09 §3.9.1]) — a concern of the invocation path, not of a
		// STORED wait record, which exists only up to and including the
		// human decision. A wire value ever claiming StateExecuting or any
		// other unrecognized state is treated as corrupt.
		return Approval{}, perr.New(perr.Internal, "APPROVAL_DECODE_UNKNOWN_STATE", perr.I("state", string(w.State)))
	}
}
