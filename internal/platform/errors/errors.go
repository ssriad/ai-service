// Package errors is the platform error taxonomy ([A7]).
//
// The type has NO free-text message field ([ADR-0037]). Text is rendered per
// audience from code and typed attributes ([A7 §3.4]). This is [18 §3.13.2]'s
// content-leakage control made structural: there is nowhere to interpolate a
// request into an error, so `fmt.Errorf("failed for %v", req)` cannot exist.
//
// Note: this package is itself permitted-shared ([03 §3.2.1]) and does not use
// the errconstruct-banned constructors — it IS the replacement for them.
package errors

import "strings"

// Class is the coarse taxonomy driving retryability, fallback, and gRPC
// mapping ([A7 §3.2]).
type Class string

const (
	Invalid            Class = "Invalid"
	NotFound           Class = "NotFound"
	Conflict           Class = "Conflict"
	FailedPrecondition Class = "FailedPrecondition"
	Unauthenticated    Class = "Unauthenticated"
	Denied             Class = "Denied"
	ResourceExhausted  Class = "ResourceExhausted"
	DeadlineExceeded   Class = "DeadlineExceeded"
	Cancelled          Class = "Cancelled"
	Unavailable        Class = "Unavailable"
	Overloaded         Class = "Overloaded"
	Unimplemented      Class = "Unimplemented"
	UnknownEffect      Class = "UnknownEffect"
	Internal           Class = "Internal"
	DataLoss           Class = "DataLoss"
)

// Disclosure is an attribute's visibility level ([A7 §3.1.2]).
type Disclosure int

const (
	Public     Disclosure = iota // caller, model, operator
	Tenant                       // caller and operator, not the model
	InternalD                    // operator only
	Restricted                   // Zone 3 only; absent from any ordinary export
)

// Attr is a typed, disclosure-levelled attribute. There is no free-text
// message; detail lives here.
type Attr struct {
	Key   string
	Value string
	Level Disclosure
}

// Error is a structured platform error.
type Error struct {
	class Class
	code  string
	attrs []Attr
	cause *Error
}

// New constructs an error. Code is an enumerated reason, not prose.
func New(class Class, code string, attrs ...Attr) *Error {
	return &Error{class: class, code: code, attrs: attrs}
}

// Wrap preserves the chain. The outer class governs mechanism, and wrapping may
// narrow but not widen retryability ([A7 §3.7]) — enforced by callers choosing
// the outer class deliberately.
func Wrap(cause *Error, class Class, code string, attrs ...Attr) *Error {
	return &Error{class: class, code: code, attrs: attrs, cause: cause}
}

func (e *Error) Class() Class  { return e.class }
func (e *Error) Code() string  { return e.code }
func (e *Error) Cause() *Error { return e.cause }

// Error renders a minimal, audience-neutral string: class and code only. It
// deliberately contains no attribute values, so even a stray %v cannot leak
// content ([A7 §3.1]). Audience projections live in the gRPC adapter.
func (e *Error) Error() string {
	return string(e.class) + "/" + e.code
}

// Attrs returns attributes at or below the given disclosure level, so a
// projection can filter by audience ([A7 §3.4]).
func (e *Error) Attrs(max Disclosure) []Attr {
	out := make([]Attr, 0, len(e.attrs))
	for _, a := range e.attrs {
		if a.Level <= max {
			out = append(out, a)
		}
	}
	return out
}

// Retryable maps class to retryability ([A7 §3.5]). Dispatch state and
// idempotency refine this at the call site; this is the class-level default.
func (e *Error) Retryable() bool {
	switch e.class {
	case ResourceExhausted, DeadlineExceeded, Unavailable, Overloaded, Conflict:
		return true
	default:
		return false
	}
}

// Is reports class equality, for errors.Is-style inspection ([25 §7]).
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.class == e.class && (t.code == "" || t.code == e.code)
}

// P builds a public attribute; T tenant; I internal; R restricted.
func P(k, v string) Attr { return Attr{k, v, Public} }
func T(k, v string) Attr { return Attr{k, v, Tenant} }
func I(k, v string) Attr { return Attr{k, v, InternalD} }
func R(k, v string) Attr { return Attr{k, v, Restricted} }

// AsError extracts a *Error from any error, or wraps an unknown one as
// Internal — foreign errors never escape untranslated ([A7 §3.8]).
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*Error); ok {
		return e
	}
	return New(Internal, "UNMAPPED", I("origin", strings.TrimSpace(err.Error())))
}
