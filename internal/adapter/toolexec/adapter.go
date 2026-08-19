package toolexec

import (
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
)

// Adapter implements internal/app/toolexec.ArgumentValidator over
// ValidateArguments — the thin port-conformance wrapper the composition
// root wires in, mapping this package's own ValidationOutcome/Coercion
// types to the app-layer's port-level mirrors ([03 §9.1]: app must not
// import this adapter's types directly, so a mapping step is unavoidable
// here rather than in internal/app/toolexec itself).
type Adapter struct{}

// NewAdapter constructs the validator adapter. Stateless: ValidateArguments
// is a pure function of its inputs, so there is nothing to inject.
func NewAdapter() Adapter { return Adapter{} }

var _ apptoolexec.ArgumentValidator = Adapter{}

// Validate implements apptoolexec.ArgumentValidator.
func (Adapter) Validate(arguments, schema, validationRules []byte) (apptoolexec.ValidationOutcome, error) {
	out, err := ValidateArguments(arguments, schema, validationRules)
	if err != nil {
		return apptoolexec.ValidationOutcome{}, err
	}
	violations := make([]apptoolexec.FieldViolation, 0, len(out.Violations.Violations))
	for _, v := range out.Violations.Violations {
		violations = append(violations, apptoolexec.FieldViolation{Field: v.Field, Reason: v.Reason})
	}
	return apptoolexec.ValidationOutcome{Arguments: out.Arguments, Violations: violations}, nil
}
