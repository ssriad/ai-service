// Package money is an immutable, deterministic monetary value type ([14 §3.9]).
// It exists so cost figures never touch floating-point arithmetic — a float
// dollar amount accumulates rounding error, and a cost ledger that must
// reconcile against a provider invoice ([23 §6]) cannot afford it.
//
// Scope is deliberately minimal ([ADR-0000 P23], increment ruling): a currency
// and an integer count of minor units, exact arithmetic, and nothing else. No
// formatting, no locale, no exchange rates, no persistence — those are other
// layers' concerns. An Amount is a value object: copying it is safe, it has no
// identity, and every operation returns a new Amount rather than mutating.
package money

import perr "github.com/airuntime/platform/internal/platform/errors"

// Amount is a monetary value: an ISO-4217-style currency code and a signed count
// of that currency's minor units (cents, etc.). It is immutable — all fields are
// unexported and every method returns a new value — so it is safe to share
// across goroutines without synchronization.
type Amount struct {
	currency string
	minor    int64
}

// Zero is the additive identity for a currency: zero minor units. A zero Amount
// added to any Amount of the same currency returns that Amount unchanged.
func Zero(currency string) Amount {
	return Amount{currency: currency, minor: 0}
}

// New constructs an Amount from a currency code and a count of minor units.
// The currency must be non-empty; minor units may be negative (a credit or an
// adjustment). Precision beyond the minor unit is not representable by design —
// there is no sub-cent, so there is no rounding to get wrong.
func New(currency string, minor int64) (Amount, error) {
	if currency == "" {
		return Amount{}, perr.New(perr.Invalid, "MONEY_CURRENCY_REQUIRED")
	}
	return Amount{currency: currency, minor: minor}, nil
}

// Currency returns the currency code.
func (a Amount) Currency() string { return a.currency }

// Minor returns the signed count of minor units.
func (a Amount) Minor() int64 { return a.minor }

// IsZero reports whether the amount is exactly zero minor units, regardless of
// currency. A zero-valued Amount{} (no currency) is also zero.
func (a Amount) IsZero() bool { return a.minor == 0 }

// Add returns the sum of two amounts of the same currency. Mixing currencies is
// an error, not a silent conversion — this package holds no exchange rates and
// converting without one would fabricate a figure. Overflow is an error rather
// than a wraparound, because a silently wrapped cost is worse than a failed one.
func (a Amount) Add(b Amount) (Amount, error) {
	if a.currency != b.currency {
		return Amount{}, perr.New(perr.Invalid, "MONEY_CURRENCY_MISMATCH",
			perr.I("left", a.currency), perr.I("right", b.currency))
	}
	sum, ok := addOverflow(a.minor, b.minor)
	if !ok {
		return Amount{}, perr.New(perr.Invalid, "MONEY_OVERFLOW")
	}
	return Amount{currency: a.currency, minor: sum}, nil
}

// Scale multiplies the amount by an integer factor (e.g. tokens × per-token
// minor units done elsewhere, or summing N identical charges). Integer-only so
// the result stays exact; overflow is an error.
func (a Amount) Scale(factor int64) (Amount, error) {
	prod, ok := mulOverflow(a.minor, factor)
	if !ok {
		return Amount{}, perr.New(perr.Invalid, "MONEY_OVERFLOW")
	}
	return Amount{currency: a.currency, minor: prod}, nil
}

// Equal reports whether two amounts are the same currency and same minor units.
// Two zero amounts of different currencies are NOT equal — currency is part of
// identity — except that any two Amount{} (empty currency, zero) are equal.
func (a Amount) Equal(b Amount) bool {
	return a.currency == b.currency && a.minor == b.minor
}

// Compare orders two amounts of the same currency: -1 if a<b, 0 if equal, +1 if
// a>b. Comparing across currencies is an error — there is no cross-currency
// ordering without a rate.
func (a Amount) Compare(b Amount) (int, error) {
	if a.currency != b.currency {
		return 0, perr.New(perr.Invalid, "MONEY_CURRENCY_MISMATCH",
			perr.I("left", a.currency), perr.I("right", b.currency))
	}
	switch {
	case a.minor < b.minor:
		return -1, nil
	case a.minor > b.minor:
		return 1, nil
	default:
		return 0, nil
	}
}

// addOverflow adds two int64s, reporting false on signed overflow.
func addOverflow(x, y int64) (int64, bool) {
	sum := x + y
	// Overflow occurred iff the operands share a sign that differs from the sum.
	if (x > 0 && y > 0 && sum < 0) || (x < 0 && y < 0 && sum > 0) {
		return 0, false
	}
	return sum, true
}

// mulOverflow multiplies two int64s, reporting false on signed overflow.
func mulOverflow(x, y int64) (int64, bool) {
	if x == 0 || y == 0 {
		return 0, true
	}
	// Guard the non-invertible MinInt64 × -1 case in either operand order before
	// multiplying (the product would overflow and the division check below cannot
	// recover it).
	if (x == minInt64 && y == -1) || (y == minInt64 && x == -1) {
		return 0, false
	}
	prod := x * y
	if prod/y != x {
		return 0, false
	}
	return prod, true
}

const minInt64 = -1 << 63
