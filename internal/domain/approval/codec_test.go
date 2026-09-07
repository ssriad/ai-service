package approval

import (
	"encoding/json"
	"testing"
)

func testRequest(t *testing.T) Request {
	t.Helper()
	return Request{
		Binding:            Binding{RunID: "run1", StepID: "step1", ToolID: "crm.send_email@1.0.0", Digest: DigestArguments([]byte(`{"a":1}`))},
		CapabilityID:       "crm.send_email",
		SideEffectClass:    "write",
		Summary:            "Send an email to the customer",
		CostEstimateMicros: 1000,
		DeadlineUnixMillis: 1893456000000,
	}
}

func TestEncodeDecodeApproval_RoundTripsAwaitingApproval(t *testing.T) {
	a, err := NewRequest(testRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeApproval(a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeApproval(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.State() != StateAwaitingApproval {
		t.Fatalf("state = %v, want AwaitingApproval", got.State())
	}
	if got.Request().Binding != a.Request().Binding {
		t.Fatalf("binding mismatch: got %+v, want %+v", got.Request().Binding, a.Request().Binding)
	}
}

func TestEncodeDecodeApproval_RoundTripsApproved(t *testing.T) {
	a, err := NewRequest(testRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.Approve("human-1")
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeApproval(a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeApproval(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.State() != StateApproved || got.Approver() != "human-1" {
		t.Fatalf("got state=%v approver=%q, want Approved/human-1", got.State(), got.Approver())
	}
}

func TestEncodeDecodeApproval_RoundTripsRejected(t *testing.T) {
	a, err := NewRequest(testRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.Reject("human-2")
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeApproval(a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeApproval(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.State() != StateRejected || got.Approver() != "human-2" {
		t.Fatalf("got state=%v approver=%q, want Rejected/human-2", got.State(), got.Approver())
	}
}

func TestEncodeDecodeApproval_RoundTripsTimedOut(t *testing.T) {
	a, err := NewRequest(testRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	a, err = a.TimeOut()
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeApproval(a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeApproval(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.State() != StateTimedOut {
		t.Fatalf("state = %v, want TimedOut", got.State())
	}
}

func TestDecodeApproval_RejectsMalformedJSON(t *testing.T) {
	if _, err := DecodeApproval([]byte("not json")); err == nil {
		t.Fatal("expected an error decoding malformed JSON")
	}
}

func TestDecodeApproval_RejectsUnknownState(t *testing.T) {
	a, err := NewRequest(testRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeApproval(a)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the state field via a generic map round trip rather than
	// constructing an illegal Approval value directly (which the type
	// system itself prevents).
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["state"] = "not_a_real_state"
	remarshaled, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeApproval(remarshaled); err == nil {
		t.Fatal("expected an error decoding an unknown state")
	}
}
