package errors

import "testing"

func TestAttrs_FiltersByDisclosure(t *testing.T) {
	e := New(Denied, "SCOPE_REQUIRED",
		P("public_key", "ok"),
		I("scope", "conversation.start"),
		R("secret", "value"),
	)
	pub := e.Attrs(Public)
	if len(pub) != 1 || pub[0].Key != "public_key" {
		t.Fatalf("public projection leaked non-public attrs: %+v", pub)
	}
	for _, a := range pub {
		if a.Level != Public {
			t.Fatalf("attr %q above public disclosure escaped", a.Key)
		}
	}
}

func TestError_NoContentInString(t *testing.T) {
	e := New(Invalid, "BAD", T("id", "sensitive-12345"))
	if got := e.Error(); got != "Invalid/BAD" {
		t.Fatalf("Error() = %q; must be class/code only, no attr values", got)
	}
}

func TestRetryable(t *testing.T) {
	table := map[Class]bool{
		Unavailable: true, Overloaded: true, Conflict: true,
		Invalid: false, NotFound: false, Denied: false, Internal: false,
	}
	for c, want := range table {
		if got := New(c, "X").Retryable(); got != want {
			t.Fatalf("%s retryable = %v, want %v", c, got, want)
		}
	}
}

func TestAsError_WrapsForeign(t *testing.T) {
	e := AsError(errString("boom"))
	if e.Class() != Internal || e.Code() != "UNMAPPED" {
		t.Fatalf("foreign error mapped to %s/%s", e.Class(), e.Code())
	}
}

type errString string

func (e errString) Error() string { return string(e) }
