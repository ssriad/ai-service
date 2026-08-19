package pluginhost

import (
	"sync"
	"testing"
	"time"

	apppluginhost "github.com/airuntime/platform/internal/app/pluginhost"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// fixedClock lets tests advance time deterministically.
type fixedClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFixedClock() *fixedClock { return &fixedClock{t: time.Unix(0, 0)} }
func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fixedClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestNewBindingStore_RequiresTTLAndClock(t *testing.T) {
	if _, err := NewBindingStore(BindingStoreConfig{}, newFixedClock()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_BINDING_TTL_REQUIRED" {
		t.Fatalf("expected TTL-required rejection, got %v", err)
	}
	if _, err := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, nil); err == nil || perr.AsError(err).Code() != "PLUGINHOST_CLOCK_REQUIRED" {
		t.Fatalf("expected clock-required rejection, got %v", err)
	}
}

func TestBindingStore_IssueThenValidateSucceeds(t *testing.T) {
	clk := newFixedClock()
	s, err := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	if err != nil {
		t.Fatal(err)
	}
	s.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	if !s.Validate("tok-1", "crm.send_email", "1.0.0", "principal-1") {
		t.Fatal("a freshly issued binding should validate")
	}
}

// --- Confused-deputy resistance: EVERY field must match ---

func TestBindingStore_Validate_WrongCapabilityRejected(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	s.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	if s.Validate("tok-1", "crm.delete_all", "1.0.0", "principal-1") {
		t.Fatal("a token issued for one capability must not validate against a different capability")
	}
}

func TestBindingStore_Validate_WrongVersionRejected(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	s.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	if s.Validate("tok-1", "crm.send_email", "2.0.0", "principal-1") {
		t.Fatal("a token issued for one version must not validate against a different version")
	}
}

// The core confused-deputy scenario [04 I8]/[05 §3.5.1] names: a DIFFERENT
// principal must never be able to spend a binding issued to someone else,
// even holding the exact right token string (e.g. leaked via a shared log
// line or a bug elsewhere).
func TestBindingStore_Validate_WrongPrincipalRejected(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	s.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	if s.Validate("tok-1", "crm.send_email", "1.0.0", "principal-2") {
		t.Fatal("a binding issued to one principal must never validate for a different principal")
	}
}

func TestBindingStore_Validate_UnknownTokenRejected(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	if s.Validate("never-issued", "crm.send_email", "1.0.0", "principal-1") {
		t.Fatal("an unknown token must never validate")
	}
}

// --- Expiry ---

func TestBindingStore_Validate_ExpiredTokenRejected(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	s.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	clk.advance(61 * time.Second)
	if s.Validate("tok-1", "crm.send_email", "1.0.0", "principal-1") {
		t.Fatal("an expired binding must not validate")
	}
}

func TestBindingStore_Validate_JustBeforeExpirySucceeds(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	s.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	clk.advance(59 * time.Second)
	if !s.Validate("tok-1", "crm.send_email", "1.0.0", "principal-1") {
		t.Fatal("a binding just before its TTL should still validate")
	}
}

// --- Sweep ---

func TestBindingStore_SweepRemovesExpiredEntriesOnly(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)
	s.Issue("expiring", "crm.send_email", "1.0.0", "principal-1")

	clk.advance(61 * time.Second)
	s.Issue("fresh", "crm.send_email", "1.0.0", "principal-1")

	if s.Len() != 2 {
		t.Fatalf("expected 2 entries before sweep, got %d", s.Len())
	}
	s.Sweep()
	if s.Len() != 1 {
		t.Fatalf("expected 1 entry after sweep (only the expired one removed), got %d", s.Len())
	}
	if !s.Validate("fresh", "crm.send_email", "1.0.0", "principal-1") {
		t.Fatal("the fresh entry should have survived the sweep")
	}
}

// --- Satisfies the app-layer port ---

func TestBindingStore_ImplementsAppPort(t *testing.T) {
	var _ apppluginhost.Bindings = (*BindingStore)(nil)
}

// --- Concurrency ---

func TestBindingStore_ConcurrentIssueAndValidate(t *testing.T) {
	clk := newFixedClock()
	s, _ := NewBindingStore(BindingStoreConfig{TTL: time.Minute}, clk)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			token := apppluginhost.BindingToken("tok")
			s.Issue(token, "crm.send_email", "1.0.0", "principal-1")
			s.Validate(token, "crm.send_email", "1.0.0", "principal-1")
		}(i)
	}
	wg.Wait()
}
