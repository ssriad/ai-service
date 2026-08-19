package approval

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func validRequest(args []byte) Request {
	return Request{
		Binding: Binding{
			RunID: "run-1", StepID: "step-1", ToolID: "crm.send_email@1.0.0",
			Digest: DigestArguments(args),
		},
		CapabilityID: "crm.send_email", SideEffectClass: "external_effect",
		Summary:            "Send a welcome email to the new contact",
		CostEstimateMicros: 100, DeadlineUnixMillis: 1_700_000_000_000,
	}
}

// --- Digest ---

func TestDigestArguments_SameBytesSameDigest(t *testing.T) {
	a := []byte(`{"amount":100}`)
	b := []byte(`{"amount":100}`)
	if DigestArguments(a) != DigestArguments(b) {
		t.Fatal("identical byte sequences must produce identical digests")
	}
}

func TestDigestArguments_DifferentBytesDifferentDigest(t *testing.T) {
	small := DigestArguments([]byte(`{"amount":100}`))
	large := DigestArguments([]byte(`{"amount":100000}`))
	if small == large {
		t.Fatal("different argument bytes must never produce the same digest — this IS the security property")
	}
}

// --- NewRequest validation ---

func TestNewRequest_ValidSucceeds(t *testing.T) {
	args := []byte(`{"to":"a@example.com"}`)
	a, err := NewRequest(validRequest(args))
	if err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	if a.State() != StateAwaitingApproval {
		t.Fatalf("state = %q, want awaiting_approval", a.State())
	}
}

func TestNewRequest_RequiredFields(t *testing.T) {
	args := []byte(`{}`)
	table := []struct {
		name string
		mut  func(*Request)
		code string
	}{
		{"missing_run_id", func(r *Request) { r.Binding.RunID = "" }, "APPROVAL_RUN_ID_REQUIRED"},
		{"missing_step_id", func(r *Request) { r.Binding.StepID = "" }, "APPROVAL_STEP_ID_REQUIRED"},
		{"missing_tool_id", func(r *Request) { r.Binding.ToolID = "" }, "APPROVAL_TOOL_ID_REQUIRED"},
		{"missing_digest", func(r *Request) { r.Binding.Digest = "" }, "APPROVAL_DIGEST_REQUIRED"},
		{"missing_capability_id", func(r *Request) { r.CapabilityID = "" }, "APPROVAL_CAPABILITY_ID_REQUIRED"},
		{"missing_summary", func(r *Request) { r.Summary = "" }, "APPROVAL_SUMMARY_REQUIRED"},
		{"negative_cost", func(r *Request) { r.CostEstimateMicros = -1 }, "APPROVAL_COST_ESTIMATE_NEGATIVE"},
		{"missing_deadline", func(r *Request) { r.DeadlineUnixMillis = 0 }, "APPROVAL_DEADLINE_REQUIRED"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			req := validRequest(args)
			tc.mut(&req)
			_, err := NewRequest(req)
			if err == nil {
				t.Fatal("expected rejection")
			}
			if code := perr.AsError(err).Code(); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

// --- Approve / Reject / TimeOut / Cancel / Invalidate ---

func TestApprove_RecordsApproverAndTransitions(t *testing.T) {
	args := []byte(`{"to":"a@example.com"}`)
	a, err := NewRequest(validRequest(args))
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.Approve("manager@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if a.State() != StateApproved {
		t.Fatalf("state = %q, want approved", a.State())
	}
	if a.Approver() != "manager@example.com" {
		t.Fatal("approver not recorded")
	}
}

func TestApprove_RequiresApprover(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	_, err := a.Approve("")
	if err == nil || perr.AsError(err).Code() != "APPROVAL_APPROVER_REQUIRED" {
		t.Fatalf("expected approver-required rejection, got %v", err)
	}
}

func TestReject_IsTerminal(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	a, err := a.Reject("manager@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if a.State() != StateRejected {
		t.Fatalf("state = %q, want rejected", a.State())
	}
	if !a.State().Terminal() {
		t.Fatal("Rejected must be Terminal")
	}
	if _, err := a.Approve("someone"); err == nil {
		t.Fatal("a rejected approval must not be approvable afterward")
	}
}

func TestTimeOut_DeniesByDefault(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	a, err := a.TimeOut()
	if err != nil {
		t.Fatal(err)
	}
	if a.State() != StateTimedOut || !a.State().Terminal() {
		t.Fatal("TimeOut must reach a terminal TimedOut state — expiry denies")
	}
}

func TestCancel_FromAwaitingApproval(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	a, err := a.Cancel()
	if err != nil {
		t.Fatal(err)
	}
	if a.State() != StateCancelled {
		t.Fatalf("state = %q, want cancelled", a.State())
	}
}

func TestInvalidate_RequiresReason(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	_, err := a.Invalidate("")
	if err == nil || perr.AsError(err).Code() != "APPROVAL_INVALIDATION_REASON_REQUIRED" {
		t.Fatalf("expected reason-required rejection, got %v", err)
	}
	a, err = a.Invalidate("grant_revoked")
	if err != nil {
		t.Fatal(err)
	}
	if a.State() != StateInvalidated {
		t.Fatalf("state = %q, want invalidated", a.State())
	}
}

// --- Illegal transitions ---

func TestApproval_IllegalTransitionsRejected(t *testing.T) {
	table := []struct {
		name string
		run  func(t *testing.T) error
	}{
		{"approve_after_reject", func(t *testing.T) error {
			a, _ := NewRequest(validRequest([]byte(`{}`)))
			a, _ = a.Reject("x")
			_, err := a.Approve("y")
			return err
		}},
		{"reject_after_timeout", func(t *testing.T) error {
			a, _ := NewRequest(validRequest([]byte(`{}`)))
			a, _ = a.TimeOut()
			_, err := a.Reject("y")
			return err
		}},
		{"consume_without_approval", func(t *testing.T) error {
			a, _ := NewRequest(validRequest([]byte(`{}`)))
			_, err := a.Consume([]byte(`{}`))
			return err
		}},
		{"double_approve", func(t *testing.T) error {
			a, _ := NewRequest(validRequest([]byte(`{}`)))
			a, _ = a.Approve("x")
			_, err := a.Approve("y")
			return err
		}},
		{"cancel_after_approved", func(t *testing.T) error {
			a, _ := NewRequest(validRequest([]byte(`{}`)))
			a, _ = a.Approve("x")
			_, err := a.Cancel()
			return err
		}},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(t)
			if err == nil {
				t.Fatal("expected an illegal-transition rejection")
			}
			if code := perr.AsError(err).Code(); code != "APPROVAL_ILLEGAL_TRANSITION" {
				t.Fatalf("code = %q, want APPROVAL_ILLEGAL_TRANSITION", code)
			}
		})
	}
}

// --- Consume: the security-critical path ---

func TestConsume_MatchingDigestSucceeds(t *testing.T) {
	args := []byte(`{"to":"a@example.com","amount":100}`)
	a, _ := NewRequest(validRequest(args))
	a, err := a.Approve("manager@example.com")
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.Consume(args) // the SAME bytes
	if err != nil {
		t.Fatalf("Consume with matching arguments should succeed: %v", err)
	}
	if a.State() != StateExecuting {
		t.Fatalf("state = %q, want executing", a.State())
	}
}

// THE core security property [09 §3.9.1] names by name: "an approval for
// 'transfer 100' could be replayed against 'transfer 100000'."
func TestConsume_ReplayAgainstAlteredArgumentsIsRejected(t *testing.T) {
	original := []byte(`{"amount":100}`)
	altered := []byte(`{"amount":100000}`)

	a, _ := NewRequest(validRequest(original))
	a, err := a.Approve("manager@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Consume(altered)
	if err == nil {
		t.Fatal("an approval must NOT be consumable against altered arguments — this is the named vulnerability")
	}
	if code := perr.AsError(err).Code(); code != "APPROVAL_ARGUMENT_DIGEST_MISMATCH" {
		t.Fatalf("code = %q, want APPROVAL_ARGUMENT_DIGEST_MISMATCH", code)
	}
}

func TestConsume_RequiresPriorApproval(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	// Still AwaitingApproval — never Approved.
	_, err := a.Consume(args)
	if err == nil || perr.AsError(err).Code() != "APPROVAL_ILLEGAL_TRANSITION" {
		t.Fatalf("Consume from a non-Approved state must be rejected as an illegal transition, got %v", err)
	}
}

func TestConsume_CanOnlyBeCalledOnce(t *testing.T) {
	args := []byte(`{}`)
	a, _ := NewRequest(validRequest(args))
	a, _ = a.Approve("x")
	a, err := a.Consume(args)
	if err != nil {
		t.Fatal(err)
	}
	// A second Consume must fail — Executing is Terminal.
	_, err = a.Consume(args)
	if err == nil {
		t.Fatal("an approval must not be consumable twice")
	}
}

// --- Determinism/isolation: an approval's own bytes never leak across a
// different (run, step) pair even with identical arguments. ---

func TestBinding_DifferentRunsWithIdenticalArgumentsAreDistinctApprovals(t *testing.T) {
	args := []byte(`{"amount":100}`)
	req1 := validRequest(args)
	req2 := validRequest(args)
	req2.Binding.RunID = "run-2"

	a1, err := NewRequest(req1)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := NewRequest(req2)
	if err != nil {
		t.Fatal(err)
	}
	// The DIGESTS may coincide (same argument bytes), but the bindings —
	// and therefore what each approval actually authorizes — must differ.
	if a1.Request().Binding.RunID == a2.Request().Binding.RunID {
		t.Fatal("test setup error: expected distinct run IDs")
	}
	if a1.Request().Binding.Digest != a2.Request().Binding.Digest {
		t.Fatal("identical argument bytes should produce the same digest component")
	}
}

// --- Immutability ---

func TestApproval_TransitionsReturnNewValueNotMutateReceiver(t *testing.T) {
	args := []byte(`{}`)
	original, _ := NewRequest(validRequest(args))
	advanced, err := original.Approve("x")
	if err != nil {
		t.Fatal(err)
	}
	if original.State() != StateAwaitingApproval {
		t.Fatalf("original value mutated: state=%q", original.State())
	}
	if advanced.State() != StateApproved {
		t.Fatalf("advanced value state=%q, want approved", advanced.State())
	}
}

// --- Terminal state coverage ---

func TestState_TerminalStates(t *testing.T) {
	terminal := []State{StateExecuting, StateRejected, StateTimedOut, StateCancelled, StateInvalidated}
	for _, s := range terminal {
		if !s.Terminal() {
			t.Fatalf("%q should be Terminal", s)
		}
	}
	nonTerminal := []State{StatePolicyEvaluated, StateAwaitingApproval, StateApproved}
	for _, s := range nonTerminal {
		if s.Terminal() {
			t.Fatalf("%q should NOT be Terminal", s)
		}
	}
}
