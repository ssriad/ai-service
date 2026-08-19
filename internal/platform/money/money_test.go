package money

import (
	"sync"
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func TestNew_RequiresCurrency(t *testing.T) {
	if _, err := New("", 100); err == nil {
		t.Fatal("expected error for empty currency")
	} else if perr.AsError(err).Code() != "MONEY_CURRENCY_REQUIRED" {
		t.Fatalf("code = %s", perr.AsError(err).Code())
	}
	a, err := New("USD", 100)
	if err != nil {
		t.Fatal(err)
	}
	if a.Currency() != "USD" || a.Minor() != 100 {
		t.Fatalf("unexpected amount: %+v", a)
	}
}

func TestAdd_SameCurrency(t *testing.T) {
	a, _ := New("USD", 150)
	b, _ := New("USD", 250)
	sum, err := a.Add(b)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Minor() != 400 || sum.Currency() != "USD" {
		t.Fatalf("sum = %+v", sum)
	}
	// Immutability: operands unchanged.
	if a.Minor() != 150 || b.Minor() != 250 {
		t.Fatal("Add mutated an operand")
	}
}

func TestAdd_CurrencyMismatchIsError(t *testing.T) {
	a, _ := New("USD", 100)
	b, _ := New("EUR", 100)
	if _, err := a.Add(b); err == nil || perr.AsError(err).Code() != "MONEY_CURRENCY_MISMATCH" {
		t.Fatalf("expected MONEY_CURRENCY_MISMATCH, got %v", err)
	}
}

func TestAdd_OverflowIsError(t *testing.T) {
	a, _ := New("USD", 1<<62)
	b, _ := New("USD", 1<<62)
	if _, err := a.Add(b); err == nil || perr.AsError(err).Code() != "MONEY_OVERFLOW" {
		t.Fatalf("expected MONEY_OVERFLOW, got %v", err)
	}
	// Negative overflow too.
	c, _ := New("USD", minInt64)
	d, _ := New("USD", -1)
	if _, err := c.Add(d); err == nil {
		t.Fatal("expected overflow on negative")
	}
}

func TestScale(t *testing.T) {
	a, _ := New("USD", 7)
	got, err := a.Scale(1000)
	if err != nil {
		t.Fatal(err)
	}
	if got.Minor() != 7000 {
		t.Fatalf("scale = %d", got.Minor())
	}
	// Scale by zero is zero.
	z, _ := a.Scale(0)
	if !z.IsZero() {
		t.Fatalf("scale by 0 = %d", z.Minor())
	}
}

func TestScale_OverflowIsError(t *testing.T) {
	a, _ := New("USD", 1<<40)
	if _, err := a.Scale(1 << 40); err == nil || perr.AsError(err).Code() != "MONEY_OVERFLOW" {
		t.Fatalf("expected overflow, got %v", err)
	}
	// The MinInt64 × -1 edge.
	m, _ := New("USD", minInt64)
	if _, err := m.Scale(-1); err == nil {
		t.Fatal("expected overflow on minInt64 * -1")
	}
}

func TestEqualAndCompare(t *testing.T) {
	a, _ := New("USD", 100)
	b, _ := New("USD", 100)
	c, _ := New("USD", 200)
	d, _ := New("EUR", 100)

	if !a.Equal(b) {
		t.Fatal("equal amounts not equal")
	}
	if a.Equal(c) || a.Equal(d) {
		t.Fatal("unequal amounts reported equal")
	}
	if cmp, _ := a.Compare(c); cmp != -1 {
		t.Fatalf("compare a<c = %d", cmp)
	}
	if cmp, _ := c.Compare(a); cmp != 1 {
		t.Fatalf("compare c>a = %d", cmp)
	}
	if cmp, _ := a.Compare(b); cmp != 0 {
		t.Fatalf("compare a==b = %d", cmp)
	}
	if _, err := a.Compare(d); err == nil {
		t.Fatal("expected mismatch error comparing currencies")
	}
}

func TestZeroAndIsZero(t *testing.T) {
	z := Zero("USD")
	if !z.IsZero() || z.Currency() != "USD" {
		t.Fatalf("zero = %+v", z)
	}
	a, _ := New("USD", 5)
	sum, _ := a.Add(z)
	if !sum.Equal(a) {
		t.Fatal("adding zero changed the amount")
	}
}

// Determinism: the same operations always produce the same result.
func TestDeterministic(t *testing.T) {
	for i := 0; i < 1000; i++ {
		a, _ := New("USD", 12345)
		b, _ := New("USD", 67890)
		s1, _ := a.Add(b)
		s2, _ := a.Add(b)
		if !s1.Equal(s2) {
			t.Fatal("non-deterministic add")
		}
	}
}

// Race safety: an Amount is immutable, so sharing one across goroutines and
// deriving from it concurrently is safe.
func TestRaceSafety(t *testing.T) {
	base, _ := New("USD", 1000)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				s, err := base.Scale(int64(i))
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = s.Add(base)
				_ = base.Minor()
				_ = base.Currency()
			}
		}()
	}
	wg.Wait()
	if base.Minor() != 1000 {
		t.Fatal("shared base mutated under concurrency")
	}
}
