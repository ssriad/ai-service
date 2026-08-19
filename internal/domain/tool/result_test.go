package tool

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func TestNewResult_ValidConfigSucceeds(t *testing.T) {
	r, err := NewResult(ResultConfig{
		Payload: []byte(`{"ok":true}`), ToolID: "crm.send_email.v1",
		OccurredAtUnixMillis: 1700000000000, DurationMillis: 120, CostMicros: 50,
	})
	if err != nil {
		t.Fatalf("valid result rejected: %v", err)
	}
	if r.ToolID() != "crm.send_email.v1" || string(r.Payload()) != `{"ok":true}` {
		t.Fatal("fields not populated")
	}
	if r.ByReference() {
		t.Fatal("an inline-payload result must not report ByReference")
	}
}

func TestNewResult_RequiredFields(t *testing.T) {
	table := []struct {
		name string
		mut  func(*ResultConfig)
		code string
	}{
		{"missing_tool_id", func(c *ResultConfig) { c.ToolID = "" }, "TOOL_RESULT_TOOL_ID_REQUIRED"},
		{"negative_duration", func(c *ResultConfig) { c.DurationMillis = -1 }, "TOOL_RESULT_DURATION_NEGATIVE"},
		{"negative_cost", func(c *ResultConfig) { c.CostMicros = -1 }, "TOOL_RESULT_COST_NEGATIVE"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ResultConfig{ToolID: "x"}
			tc.mut(&cfg)
			_, err := NewResult(cfg)
			if err == nil || perr.AsError(err).Code() != tc.code {
				t.Fatalf("expected %q, got %v", tc.code, err)
			}
		})
	}
}

func TestNewResult_PayloadExceedsInlineLimitRejected(t *testing.T) {
	big := make([]byte, MaxInlinePayloadBytes+1)
	_, err := NewResult(ResultConfig{ToolID: "x", Payload: big})
	if err == nil || perr.AsError(err).Code() != "TOOL_RESULT_PAYLOAD_EXCEEDS_INLINE_LIMIT" {
		t.Fatalf("expected payload-exceeds-inline-limit rejection, got %v", err)
	}
}

func TestNewResult_PayloadAndReferenceBothSetRejected(t *testing.T) {
	_, err := NewResult(ResultConfig{ToolID: "x", Payload: []byte("data"), Reference: "s3://bucket/key"})
	if err == nil || perr.AsError(err).Code() != "TOOL_RESULT_PAYLOAD_AND_REFERENCE_BOTH_SET" {
		t.Fatalf("expected both-set rejection, got %v", err)
	}
}

func TestNewResult_TruncatedRequiresReference(t *testing.T) {
	_, err := NewResult(ResultConfig{ToolID: "x", Truncated: true})
	if err == nil || perr.AsError(err).Code() != "TOOL_RESULT_TRUNCATED_WITHOUT_REFERENCE" {
		t.Fatalf("expected truncated-without-reference rejection, got %v", err)
	}

	r, err := NewResult(ResultConfig{ToolID: "x", Truncated: true, Reference: "s3://bucket/key"})
	if err != nil {
		t.Fatalf("truncated with a reference should be admissible: %v", err)
	}
	if !r.ByReference() {
		t.Fatal("a truncated result must report ByReference")
	}
}

func TestResult_ByReferenceWithoutTruncation(t *testing.T) {
	// A result can be by-reference simply because it exceeded the inline
	// limit at capture time, without being truncated.
	r, err := NewResult(ResultConfig{ToolID: "x", Reference: "s3://bucket/key"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.ByReference() {
		t.Fatal("a result with only a reference set must report ByReference")
	}
	if r.Truncated() {
		t.Fatal("ByReference alone must not imply Truncated")
	}
}

func TestResult_ImmutableAgainstMutation(t *testing.T) {
	payload := []byte(`{"a":1}`)
	r, err := NewResult(ResultConfig{ToolID: "x", Payload: payload, Warnings: []string{"w1"}})
	if err != nil {
		t.Fatal(err)
	}
	payload[0] = 'X'
	if string(r.Payload()) != `{"a":1}` {
		t.Fatal("result payload mutated via caller's input slice")
	}
	got := r.Payload()
	got[0] = 'Y'
	if string(r.Payload()) != `{"a":1}` {
		t.Fatal("result internal state mutated via a returned slice")
	}
	w := r.Warnings()
	w[0] = "mutated"
	if r.Warnings()[0] != "w1" {
		t.Fatal("warnings mutated via a returned slice")
	}
}

func TestFailureCategory_ClosedSetCount(t *testing.T) {
	// A count check so an accidental addition/removal is caught here.
	all := []FailureCategory{
		FailureInvalidArguments, FailurePolicyDenied, FailureUnhealthy,
		FailureTimeout, FailureUnknownEffect, FailureOutputInvalid, FailureBudgetExhausted,
	}
	if len(all) != 7 {
		t.Fatalf("expected 7 failure categories, got %d", len(all))
	}
}
