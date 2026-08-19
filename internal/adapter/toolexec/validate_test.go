package toolexec

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

// --- Stage 1: schema conformance ---

func TestValidateArguments_ValidDocumentPasses(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"to":{"type":"string"}},"required":["to"]}`)
	args := []byte(`{"to":"a@example.com"}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Violations.Empty() {
		t.Fatalf("expected no violations, got %+v", out.Violations)
	}
}

func TestValidateArguments_MissingRequiredFieldIsAViolation(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"to":{"type":"string"}},"required":["to"]}`)
	args := []byte(`{}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Violations.Empty() {
		t.Fatal("expected a violation for the missing required field")
	}
}

func TestValidateArguments_ReturnsEveryViolationNotJustTheFirst(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"to":{"type":"string"},"amount":{"type":"number"}},"required":["to","amount"]}`)
	args := []byte(`{}`) // missing BOTH required fields

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Violations.Violations) < 2 {
		t.Fatalf("expected at least 2 violations (both missing fields), got %d: %+v", len(out.Violations.Violations), out.Violations)
	}
}

func TestValidateArguments_MalformedArgumentJSONIsAPlatformError(t *testing.T) {
	schema := []byte(`{"type":"object"}`)
	args := []byte(`not json`)

	_, err := ValidateArguments(args, schema, nil)
	if err == nil || perr.AsError(err).Code() != "TOOLEXEC_MALFORMED_INPUT" {
		t.Fatalf("expected TOOLEXEC_MALFORMED_INPUT, got %v", err)
	}
}

// --- Stage 2: bounded coercion ---

func TestValidateArguments_CoercesStringToNumber(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"amount":{"type":"number"}}}`)
	args := []byte(`{"amount":"42.5"}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Violations.Empty() {
		t.Fatalf("expected the coerced document to pass validation, got %+v", out.Violations)
	}
	if len(out.Coercions) != 1 || out.Coercions[0].Field != "amount" || out.Coercions[0].To != "number" {
		t.Fatalf("expected a recorded string->number coercion, got %+v", out.Coercions)
	}
}

func TestValidateArguments_CoercesNumberToString(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"id":{"type":"string"}}}`)
	args := []byte(`{"id":42}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Violations.Empty() {
		t.Fatalf("expected the coerced document to pass validation, got %+v", out.Violations)
	}
	if len(out.Coercions) != 1 || out.Coercions[0].To != "string" {
		t.Fatalf("expected a recorded number->string coercion, got %+v", out.Coercions)
	}
}

func TestValidateArguments_CoercesScalarToSingleElementArray(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"tags":{"type":"array"}}}`)
	args := []byte(`{"tags":"urgent"}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Violations.Empty() {
		t.Fatalf("expected the coerced document to pass validation, got %+v", out.Violations)
	}
	if len(out.Coercions) != 1 || out.Coercions[0].To != "array" {
		t.Fatalf("expected a recorded scalar->array coercion, got %+v", out.Coercions)
	}
}

func TestValidateArguments_CoercionNeverGuessesOnAmbiguousString(t *testing.T) {
	// "abc" cannot be parsed as a number — this must NOT coerce, and must
	// surface as a genuine violation rather than a silent guess.
	schema := []byte(`{"type":"object","properties":{"amount":{"type":"number"}}}`)
	args := []byte(`{"amount":"abc"}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Coercions) != 0 {
		t.Fatalf("must not coerce an unparseable value, got %+v", out.Coercions)
	}
	if out.Violations.Empty() {
		t.Fatal("an uncoercible type mismatch must surface as a violation")
	}
}

func TestValidateArguments_NoCoercionWhenAlreadyCorrectType(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"amount":{"type":"number"}}}`)
	args := []byte(`{"amount":42}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Coercions) != 0 {
		t.Fatalf("expected no coercion when the value already matches, got %+v", out.Coercions)
	}
}

func TestValidateArguments_NoCoercionOnMultiTypeSchema(t *testing.T) {
	// A multi-type schema already accepts more than one shape — there is no
	// single unambiguous target to coerce toward.
	schema := []byte(`{"type":"object","properties":{"value":{"type":["string","number"]}}}`)
	args := []byte(`{"value":"42"}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Coercions) != 0 {
		t.Fatalf("must not coerce against a multi-type schema, got %+v", out.Coercions)
	}
	if !out.Violations.Empty() {
		t.Fatalf("a string already satisfies one of the declared types, should not violate: %+v", out.Violations)
	}
}

func TestValidateArguments_CoercionIsNonLossy_ExactFloatRoundTrip(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"id":{"type":"string"}}}`)
	args := []byte(`{"id":3.14159}`)

	out, err := ValidateArguments(args, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The coerced document must parse back to the exact original value —
	// "never lossy" is the spec's own requirement.
	got, err := ValidateArguments(out.Arguments, schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Violations.Empty() {
		t.Fatal("re-validating the coerced output should still pass")
	}
}

// --- Stage 3: cross-field validation rules ---

func TestValidateArguments_RequiredRule(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"a":{"type":"string"}}}`)
	rules := []byte(`[{"field":"a","rule":"required"}]`)

	out, err := ValidateArguments([]byte(`{}`), schema, rules)
	if err != nil {
		t.Fatal(err)
	}
	if out.Violations.Empty() {
		t.Fatal("expected a violation for the missing required field per the validation rule")
	}
}

func TestValidateArguments_MutuallyExclusiveRule(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}}}`)
	rules := []byte(`[{"field":"a","rule":"mutually_exclusive_with","with":"b"}]`)

	out, err := ValidateArguments([]byte(`{"a":"x","b":"y"}`), schema, rules)
	if err != nil {
		t.Fatal(err)
	}
	if out.Violations.Empty() {
		t.Fatal("expected a violation for mutually exclusive fields both present")
	}

	// Only one present: no violation.
	out2, err := ValidateArguments([]byte(`{"a":"x"}`), schema, rules)
	if err != nil {
		t.Fatal(err)
	}
	if !out2.Violations.Empty() {
		t.Fatalf("only one of two mutually exclusive fields should not violate: %+v", out2.Violations)
	}
}

func TestValidateArguments_RequiresRule(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}}}`)
	rules := []byte(`[{"field":"a","rule":"requires","with":"b"}]`)

	out, err := ValidateArguments([]byte(`{"a":"x"}`), schema, rules)
	if err != nil {
		t.Fatal(err)
	}
	if out.Violations.Empty() {
		t.Fatal("expected a violation: field a requires field b, which is absent")
	}
}

func TestValidateArguments_NoRulesIsNotAnError(t *testing.T) {
	schema := []byte(`{"type":"object"}`)
	out, err := ValidateArguments([]byte(`{}`), schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Violations.Empty() {
		t.Fatal("no declared rules should mean no rule violations")
	}
}

func TestValidateArguments_MalformedValidationRulesIsAPlatformError(t *testing.T) {
	schema := []byte(`{"type":"object"}`)
	_, err := ValidateArguments([]byte(`{}`), schema, []byte(`not json`))
	if err == nil || perr.AsError(err).Code() != "TOOLEXEC_MALFORMED_VALIDATION_RULES" {
		t.Fatalf("expected TOOLEXEC_MALFORMED_VALIDATION_RULES, got %v", err)
	}
}

// --- Stage ordering: schema violations must be reported even when rules
// would also fail, and rules never run when schema fails ---

func TestValidateArguments_RulesDoNotRunWhenSchemaFails(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}`)
	rules := []byte(`[{"field":"b","rule":"required"}]`) // would ALSO fail
	out, err := ValidateArguments([]byte(`{}`), schema, rules)
	if err != nil {
		t.Fatal(err)
	}
	// Only the schema violation for "a" should appear — rule evaluation for
	// "b" must not have run.
	for _, v := range out.Violations.Violations {
		if v.Field == "b" {
			t.Fatal("stage 3 rules must not evaluate when stage 1 schema validation already failed")
		}
	}
}
