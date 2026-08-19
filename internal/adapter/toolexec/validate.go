// Package toolexec is the concrete tool-execution adapter (L4, [09 §3.10]) —
// argument validation, dispatch, and result normalization for a resolved
// tool invocation. It is the ONE place a JSON Schema library appears in
// this platform; internal/domain and internal/app treat schema bytes as
// opaque throughout (the same discipline the M3 gateway established:
// "SCHEMA-DIALECT validation is NOT done at call time... Gateway validates
// STRUCTURAL well-formedness + CAPABILITY compatibility ONLY; JSON Schema
// bytes treated as OPAQUE" — that ruling is about REGISTRATION-time dialect
// compatibility across providers, a DIFFERENT question from THIS package's:
// "do these arguments conform to THIS tool's already-registered schema,"
// which [09 §3.10.1] specifies as a call-time, per-invocation check. The
// two rulings answer different questions and coexist without conflict.
package toolexec

import (
	"encoding/json"
	"strconv"

	"github.com/xeipuuv/gojsonschema"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

// FieldViolation is one argument's validation failure, reported in terms a
// caller (ultimately the model, [09 §3.10.1] "The model is told which
// field failed and why, in terms it can act on") can use to retry with
// corrected arguments. field/reason are STRUCTURED, never prose — matching
// the platform-wide error-taxonomy discipline ([A7]) even though this is
// attached validation output, not a returned perr.Error.
type FieldViolation struct {
	Field  string
	Reason string
}

// ViolationSet reports every field violation found — [09 §3.10.1]
// "Rejection is informative and structured," and a caller acting on it
// needs the FULL set, not just the first, so a model can correct every
// field in one retry rather than discovering them one at a time.
type ViolationSet struct {
	Violations []FieldViolation
}

func (v ViolationSet) Empty() bool { return len(v.Violations) == 0 }

// Coercion is one applied, non-lossy type coercion — [09 §3.10.1] stage 2:
// "a bounded, documented set... Never lossy, never guessing. Coercions are
// recorded on the invocation." Recorded so an invocation's audit trail
// shows exactly what was silently adjusted, never leaving it invisible.
type Coercion struct {
	Field string
	From  string // a short type/shape label, e.g. "string"
	To    string // e.g. "number"
}

// ValidationOutcome is argument validation's total result: the possibly
// coerced arguments (re-encoded JSON, ready for stage 3 and then dispatch),
// every coercion applied, and every violation found. A non-empty Violations
// means the invocation MUST NOT proceed to policy evaluation or dispatch
// ([09 §3.6.1] "Argument validation precedes policy evaluation").
type ValidationOutcome struct {
	Arguments  []byte
	Coercions  []Coercion
	Violations ViolationSet
}

// ValidateArguments runs [09 §3.10.1]'s three stages. Coercion runs BEFORE
// the schema conformance check that gates progress to stage 3 — coercion's
// entire purpose is to make an adjacent-shaped argument document conform,
// so checking conformance before attempting it would reject exactly the
// documents coercion exists to fix. The FINAL conformance check (after
// coercion) is what stage 1 actually gates on: a document that still fails
// once every bounded coercion has been tried is a genuine violation, not a
// candidate for further correction.
//
// schema and validationRules are the tool's own declared bytes
// (tool.Tool.InputSchema()/ValidationRules() — opaque to every OTHER
// package, decoded only here). validationRules bytes are a JSON array of
// {field, rule, ...} objects in a SMALL, CLOSED rule vocabulary; this is
// NOT a general expression language — the platform's own discipline
// (bounded expression languages need an ADR, [27]'s [ADR-0024]) argues
// against inventing one here for a narrower need.
func ValidateArguments(arguments, schema, validationRules []byte) (ValidationOutcome, error) {
	coerced, coercions, err := applyCoercions(arguments, schema)
	if err != nil {
		return ValidationOutcome{}, err
	}

	// --- Stage 1: schema conformance, against the (possibly coerced) document ---
	schemaLoader := gojsonschema.NewBytesLoader(schema)
	docLoader := gojsonschema.NewBytesLoader(coerced)
	result, err := gojsonschema.Validate(schemaLoader, docLoader)
	if err != nil {
		// A malformed schema or malformed argument JSON is a platform-level
		// failure, not a per-field violation — the caller cannot "correct a
		// field" when the document itself does not parse.
		return ValidationOutcome{}, perr.New(perr.Invalid, "TOOLEXEC_MALFORMED_INPUT")
	}
	if !result.Valid() {
		out := ValidationOutcome{Arguments: coerced, Coercions: coercions}
		for _, e := range result.Errors() {
			out.Violations.Violations = append(out.Violations.Violations, FieldViolation{
				Field: e.Field(), Reason: e.Type(),
			})
		}
		return out, nil
	}

	// --- Stage 3: cross-field validation rules ---
	violations, err := applyValidationRules(coerced, validationRules)
	if err != nil {
		return ValidationOutcome{}, err
	}

	return ValidationOutcome{Arguments: coerced, Coercions: coercions, Violations: violations}, nil
}

// schemaShape is the shallow subset of a JSON Schema object this package
// reads for coercion: each top-level property's declared type. Coercion is
// intentionally SHALLOW (top-level object properties only, not nested) —
// [09 §3.10.1]'s bounded set is stated as a small, documented set, and
// extending it to arbitrary nesting depth would be extending the set, not
// implementing it. A property with no declared type, or more than one
// declared type, is left untouched: coercion needs an unambiguous target,
// and neither case names one.
type schemaShape struct {
	Properties map[string]json.RawMessage `json:"properties"`
}

// applyCoercions runs [09 §3.10.1] stage 2's bounded set — string↔number
// where unambiguous, ISO-8601 to timestamp (represented here as a string
// left as-is; the platform has no canonical timestamp JSON shape to coerce
// TO without inventing one, so this rule is a no-op placeholder that never
// fires rather than a guess at a shape nothing consumes yet), and a scalar
// wrapped into a single-element array where the schema declares "array".
// Every coercion is NON-LOSSY by construction: each case either succeeds
// exactly or is skipped, never approximated.
func applyCoercions(arguments, schema []byte) ([]byte, []Coercion, error) {
	var shape schemaShape
	if err := json.Unmarshal(schema, &shape); err != nil || len(shape.Properties) == 0 {
		return arguments, nil, nil // opaque/unshaped schema: nothing to coerce against
	}
	var doc map[string]any
	if err := json.Unmarshal(arguments, &doc); err != nil {
		return arguments, nil, nil // non-object top-level document: coercion operates on named fields
	}

	var coercions []Coercion
	for field, raw := range shape.Properties {
		declaredType, ok := singleDeclaredType(raw)
		if !ok {
			continue // no type, or more than one — no unambiguous target
		}
		val, present := doc[field]
		if !present {
			continue
		}
		if coerced, changed := coerceValue(val, declaredType); changed {
			doc[field] = coerced
			coercions = append(coercions, Coercion{Field: field, From: jsonShapeLabel(val), To: declaredType})
		}
	}
	if len(coercions) == 0 {
		return arguments, nil, nil
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return arguments, nil, perr.New(perr.Internal, "TOOLEXEC_COERCION_ENCODE_FAILED")
	}
	return out, coercions, nil
}

// singleDeclaredType extracts a property's "type" keyword when it names
// EXACTLY one JSON Schema type — a string, never an array of alternatives
// (a multi-type schema already accepts more than one shape, so there is
// nothing to coerce toward).
func singleDeclaredType(raw json.RawMessage) (string, bool) {
	var prop struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &prop); err != nil || prop.Type == "" {
		return "", false
	}
	return prop.Type, true
}

// coerceValue attempts ONE bounded, non-lossy coercion of val toward
// declaredType. Returns the original value and changed=false when val
// already matches, or when no safe coercion applies — coerceValue never
// guesses.
func coerceValue(val any, declaredType string) (any, bool) {
	switch declaredType {
	case "number", "integer":
		if s, ok := val.(string); ok {
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				return n, true
			}
		}
	case "string":
		if n, ok := val.(float64); ok {
			// Only round-trips exactly for values with no fractional
			// precision loss when re-parsed — strconv.FormatFloat with -1
			// precision is Go's own "shortest string that reparses to the
			// same float64," which is exactly the non-lossy property this
			// stage requires.
			return strconv.FormatFloat(n, 'f', -1, 64), true
		}
	case "array":
		if _, isArray := val.([]any); !isArray {
			return []any{val}, true
		}
	}
	return val, false
}

func jsonShapeLabel(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "object"
	}
}

// validationRule is one cross-field rule ([09 §3.10.1] stage 3), decoded
// from the tool's declared validation_rules bytes. A CLOSED, small
// vocabulary — not a general expression language ([27]'s bounded-language
// precedent argues against inventing one narrowly here).
type validationRule struct {
	Field string `json:"field"`
	Rule  string `json:"rule"` // "required" | "mutually_exclusive_with" | "requires"
	With  string `json:"with,omitempty"`
}

// applyValidationRules evaluates the closed rule vocabulary against the
// (already schema-valid, already coerced) arguments. validationRules bytes
// being empty means no cross-field rules are declared — not an error.
func applyValidationRules(arguments, validationRules []byte) (ViolationSet, error) {
	if len(validationRules) == 0 {
		return ViolationSet{}, nil
	}
	var rules []validationRule
	if err := json.Unmarshal(validationRules, &rules); err != nil {
		return ViolationSet{}, perr.New(perr.Invalid, "TOOLEXEC_MALFORMED_VALIDATION_RULES")
	}
	var doc map[string]any
	if err := json.Unmarshal(arguments, &doc); err != nil {
		// Arguments already passed schema validation as valid JSON, so this
		// would only happen for a non-object top-level document — rules
		// operate on fields, which presumes an object.
		return ViolationSet{}, nil
	}

	var out ViolationSet
	for _, r := range rules {
		_, hasField := doc[r.Field]
		switch r.Rule {
		case "required":
			if !hasField {
				out.Violations = append(out.Violations, FieldViolation{Field: r.Field, Reason: "required"})
			}
		case "mutually_exclusive_with":
			_, hasWith := doc[r.With]
			if hasField && hasWith {
				out.Violations = append(out.Violations, FieldViolation{Field: r.Field, Reason: "mutually_exclusive_with_" + r.With})
			}
		case "requires":
			_, hasWith := doc[r.With]
			if hasField && !hasWith {
				out.Violations = append(out.Violations, FieldViolation{Field: r.With, Reason: "required_by_" + r.Field})
			}
		}
	}
	return out, nil
}
