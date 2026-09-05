package jetstream

import (
	"encoding/json"
	"testing"
	"time"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// TestSubjectFor_MatchesTheGrammarExactly proves [17 §3.5]'s subject grammar
// ai.v1.<tenant_id>.<namespace>.<entity>.<action> — the fix for the earlier
// airuntime.events.<tenant>.<type> deviation.
func TestSubjectFor_MatchesTheGrammarExactly(t *testing.T) {
	subject, err := subjectFor(relay.Message{ID: "evt_1", TenantID: "tnt_a", Type: "conversation.started"})
	if err != nil {
		t.Fatal(err)
	}
	want := "ai.v1.tnt_a.runtime.conversation.started"
	if subject != want {
		t.Fatalf("subject = %q, want %q", subject, want)
	}
}

func TestSubjectFor_SanitizesTenantAndType(t *testing.T) {
	subject, err := subjectFor(relay.Message{ID: "evt_1", TenantID: "tnt.a*b", Type: "conversation.started"})
	if err != nil {
		t.Fatal(err)
	}
	want := "ai.v1.tnt_a_b.runtime.conversation.started"
	if subject != want {
		t.Fatalf("subject = %q, want %q — subject-token separators must not leak through from tenant/type values", subject, want)
	}
}

func TestSubjectFor_RejectsMalformedType(t *testing.T) {
	_, err := subjectFor(relay.Message{ID: "evt_1", TenantID: "tnt_a", Type: "not-a-valid-type"})
	if err == nil || perr.AsError(err).Code() != "EVENT_TYPE_MALFORMED" {
		t.Fatalf("expected EVENT_TYPE_MALFORMED for a type with no dot, got %v", err)
	}
}

// TestEnvelope_RoundTripsOpaqueNonJSONPayload proves the Payload field
// survives encode/decode even when it is not itself valid JSON — the
// []byte (not json.RawMessage) choice this depends on.
func TestEnvelope_RoundTripsOpaqueNonJSONPayload(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	original := Envelope{
		ID: "evt_1", Type: "conversation.started", SchemaVersion: 1, TenantID: "tnt_a",
		RunID: "run_1", Correlation: "corr_1", CausationID: "evt_0", OccurredAt: now,
		Producer: "conversation.Service", TraceContext: "00-abc-def-01",
		GraphNodeID: "egn_1", Payload: []byte("not valid json { ["),
	}
	body, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeEnvelope(body)
	if err != nil {
		t.Fatalf("DecodeEnvelope failed on a well-formed envelope: %v", err)
	}
	if string(decoded.Payload) != string(original.Payload) {
		t.Fatalf("payload did not round-trip: got %q, want %q", decoded.Payload, original.Payload)
	}
	if !decoded.OccurredAt.Equal(original.OccurredAt) {
		t.Fatalf("occurred_at did not round-trip: got %v, want %v", decoded.OccurredAt, original.OccurredAt)
	}
	if decoded.ID != original.ID || decoded.Type != original.Type || decoded.TenantID != original.TenantID {
		t.Fatalf("envelope identity fields did not round-trip: got %+v", decoded)
	}
}

func TestDecodeEnvelope_RejectsMalformedJSON(t *testing.T) {
	_, err := DecodeEnvelope([]byte("not json"))
	if err == nil || perr.AsError(err).Code() != "EVENT_DECODE_FAILED" {
		t.Fatalf("expected EVENT_DECODE_FAILED, got %v", err)
	}
}
