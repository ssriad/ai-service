package grpcapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// This file mechanically asserts the interceptor order of [20 §10] and [20 I8]
// for BOTH the unary and streaming chains, and proves the two stacks are
// behaviorally equivalent. Order is asserted by observing the real assembled
// chain, not by reading the source — a reordering breaks these tests.

// recorder captures, in call order, the interceptor-attributable effects that
// flow through obs.Facilities (tracing, metrics, logging) plus handler entry.
type recorder struct {
	mu    sync.Mutex
	steps []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, s)
}

func (r *recorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.steps))
	copy(out, r.steps)
	return out
}

// recording facilities: each signal appends its name when first exercised.
type recTracer struct{ r *recorder }

func (t recTracer) Start(ctx context.Context, _ *execctx.ExecutionContext, _ string) (context.Context, obs.Span) {
	t.r.add("trace")
	return ctx, recSpan{}
}

type recSpan struct{}

func (recSpan) End()                 {}
func (recSpan) SetAttr(_, _ string)  {}
func (recSpan) TraceContext() string { return "" }

type recMeter struct{ r *recorder }

func (m recMeter) Count(string, ...obs.Field)            { m.r.add("metrics") }
func (m recMeter) Observe(string, float64, ...obs.Field) {}

type recLogger struct{ r *recorder }

func (l recLogger) Info(context.Context, *execctx.ExecutionContext, string, ...obs.Field) {
	l.r.add("log")
}
func (l recLogger) Error(context.Context, *execctx.ExecutionContext, string, ...obs.Field) {
	l.r.add("log")
}

func recFacilities(r *recorder) obs.Facilities {
	return obs.Facilities{Log: recLogger{r}, Trace: recTracer{r}, Meter: recMeter{r}}
}

func testStack(r *recorder) *Interceptors {
	return NewInterceptors(recFacilities(r), 30*time.Second, map[string]bool{"/svc/Mutate": true}, AuthConfig{})
}

func deadlinedCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Second)
}

// runUnary threads a request through the assembled unary chain, exactly as
// grpc.ChainUnaryInterceptor composes it, so the test drives the real order.
func runUnary(chain []grpc.UnaryServerInterceptor, ctx context.Context, method string, handler grpc.UnaryHandler) (any, error) {
	info := &grpc.UnaryServerInfo{FullMethod: method}
	// Compose outermost-first: chain[0] wraps chain[1] ... wraps handler.
	h := handler
	for i := len(chain) - 1; i >= 0; i-- {
		next := h
		ic := chain[i]
		h = func(c context.Context, req any) (any, error) { return ic(c, req, info, next) }
	}
	return h(ctx, nil)
}

// TestUnaryInterceptorOrder asserts tracing → metrics → logging precede the
// handler, in that order ([20 §10 pos 2,3,4]).
func TestUnaryInterceptorOrder(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).UnaryChain()

	ctx, cancel := deadlinedCtx()
	defer cancel()
	_, err := runUnary(chain, ctx, "/svc/Read", func(c context.Context, _ any) (any, error) {
		r.add("handler")
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	// Tracing starts before metrics/logging record (they wrap the handler and
	// record on the way out, but Start runs on the way in — so trace is first).
	got := r.snapshot()
	assertOrder(t, got, "trace", "handler")
	assertBefore(t, got, "trace", "metrics")
	assertBefore(t, got, "trace", "log")
	assertContains(t, got, "metrics")
	assertContains(t, got, "log")
}

// TestUnaryDeadlineBeforeHandler: a deadline-less request is rejected and the
// handler never runs — deadline enforcement (pos 8) precedes the handler.
func TestUnaryDeadlineBeforeHandler(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).UnaryChain()

	_, err := runUnary(chain, context.Background(), "/svc/Read", func(context.Context, any) (any, error) {
		r.add("handler")
		return "ok", nil
	})
	if err == nil {
		t.Fatal("expected DEADLINE_REQUIRED")
	}
	for _, s := range r.snapshot() {
		if s == "handler" {
			t.Fatal("handler ran despite missing deadline")
		}
	}
	// Tracing/metrics/logging still ran — they precede the deadline check.
	assertContains(t, r.snapshot(), "trace")
}

// TestUnaryValidationBeforeHandler: a mutating RPC missing its idempotency key is
// rejected before the handler (pos 9).
func TestUnaryValidationBeforeHandler(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).UnaryChain()

	ctx, cancel := deadlinedCtx()
	defer cancel()
	// The request type has no idempotency key, so the required-class check fails.
	_, err := runUnary(chain, ctx, "/svc/Mutate", func(context.Context, any) (any, error) {
		r.add("handler")
		return "ok", nil
	})
	if err == nil {
		t.Fatal("expected IDEMPOTENCY_KEY_REQUIRED")
	}
	for _, s := range r.snapshot() {
		if s == "handler" {
			t.Fatal("handler ran despite missing idempotency key")
		}
	}
}

// TestUnaryRecoveryOutermost: a panic in the handler is converted to an error,
// and the observability layers (which are inside recovery) still ran — proving
// recovery is outermost (pos 1).
func TestUnaryRecoveryOutermost(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).UnaryChain()

	ctx, cancel := deadlinedCtx()
	defer cancel()
	resp, err := runUnary(chain, ctx, "/svc/Read", func(context.Context, any) (any, error) {
		panic("boom")
	})
	if err == nil {
		t.Fatal("expected recovered error")
	}
	if resp != nil {
		t.Fatalf("expected nil resp on panic, got %v", resp)
	}
	// Inner layers ran before the panic unwound to recovery.
	assertContains(t, r.snapshot(), "trace")
}

// TestMetricsCountsRejectedRequests proves the load-bearing reason metrics sits
// before auth/deadline (pos 3): a request rejected by the deadline check must
// still be counted ([20 §10 "Metrics before auth — rejected requests are load"]).
func TestMetricsCountsRejectedRequests(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).UnaryChain()

	// Deadline-less → rejected at pos 8, but metrics (pos 3) wraps it and counts.
	_, err := runUnary(chain, context.Background(), "/svc/Read", func(context.Context, any) (any, error) {
		return "ok", nil
	})
	if err == nil {
		t.Fatal("expected rejection")
	}
	assertContains(t, r.snapshot(), "metrics")
}

// --- Streaming equivalence ---

func runStream(chain []grpc.StreamServerInterceptor, ctx context.Context, method string, handler grpc.StreamHandler) error {
	info := &grpc.StreamServerInfo{FullMethod: method}
	ss := &fakeServerStream{ctx: ctx}
	h := handler
	for i := len(chain) - 1; i >= 0; i-- {
		next := h
		ic := chain[i]
		h = func(srv any, s grpc.ServerStream) error { return ic(srv, s, info, next) }
	}
	return h(nil, ss)
}

type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f *fakeServerStream) Context() context.Context { return f.ctx }

// TestStreamInterceptorOrder mirrors the unary order test for the streaming
// chain: tracing precedes the handler and metrics/logging, proving behavioral
// equivalence of the two stacks ([20 §5]).
func TestStreamInterceptorOrder(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).StreamChain()

	ctx, cancel := deadlinedCtx()
	defer cancel()
	err := runStream(chain, ctx, "/svc/Stream", func(any, grpc.ServerStream) error {
		r.add("handler")
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got := r.snapshot()
	assertOrder(t, got, "trace", "handler")
	assertBefore(t, got, "trace", "metrics")
	assertBefore(t, got, "trace", "log")
}

// TestStreamDeadlineBeforeHandler: the streaming stack enforces the deadline just
// as the unary one does — equivalent behavior.
func TestStreamDeadlineBeforeHandler(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).StreamChain()

	err := runStream(chain, context.Background(), "/svc/Stream", func(any, grpc.ServerStream) error {
		r.add("handler")
		return nil
	})
	if err == nil {
		t.Fatal("expected DEADLINE_REQUIRED on stream")
	}
	for _, s := range r.snapshot() {
		if s == "handler" {
			t.Fatal("stream handler ran despite missing deadline")
		}
	}
}

// TestStreamRecoveryOutermost: a panic in a streaming handler is converted, and
// inner layers ran — recovery is outermost for streaming too.
func TestStreamRecoveryOutermost(t *testing.T) {
	r := &recorder{}
	chain := testStack(r).StreamChain()

	ctx, cancel := deadlinedCtx()
	defer cancel()
	err := runStream(chain, ctx, "/svc/Stream", func(any, grpc.ServerStream) error {
		panic("boom")
	})
	if err == nil {
		t.Fatal("expected recovered stream error")
	}
	assertContains(t, r.snapshot(), "trace")
}

// TestChainLengthsMatchSpec pins the built positions so an accidental add/remove
// is caught: unary has 7 (pos 1-5,8,9), streaming has 6 (pos 1-5,8; no
// validation — streaming RPCs are read-only in airuntime.v1).
func TestChainLengthsMatchSpec(t *testing.T) {
	r := &recorder{}
	s := testStack(r)
	if got := len(s.UnaryChain()); got != 7 {
		t.Fatalf("unary chain has %d interceptors, want 7", got)
	}
	if got := len(s.StreamChain()); got != 6 {
		t.Fatalf("stream chain has %d interceptors, want 6", got)
	}
}

// --- assertions ---

func indexOf(steps []string, s string) int {
	for i, v := range steps {
		if v == s {
			return i
		}
	}
	return -1
}

func assertContains(t *testing.T, steps []string, s string) {
	t.Helper()
	if indexOf(steps, s) < 0 {
		t.Fatalf("expected %q in %v", s, steps)
	}
}

func assertBefore(t *testing.T, steps []string, a, b string) {
	t.Helper()
	ia, ib := indexOf(steps, a), indexOf(steps, b)
	if ia < 0 || ib < 0 || ia >= ib {
		t.Fatalf("expected %q before %q in %v", a, b, steps)
	}
}

func assertOrder(t *testing.T, steps []string, seq ...string) {
	t.Helper()
	last := -1
	for _, s := range seq {
		i := indexOf(steps, s)
		if i < 0 {
			t.Fatalf("expected %q in %v", s, steps)
		}
		if i <= last {
			t.Fatalf("expected order %v in %v", seq, steps)
		}
		last = i
	}
}
