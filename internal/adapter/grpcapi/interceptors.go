package grpcapi

import (
	"context"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/obs"
)

// This file is the gRPC interceptor stack ([20 §10]). Order is load-bearing:
// the composition root assembles the chain outermost-first exactly as §10
// prescribes, and interceptor_order_test.go asserts that order mechanically
// ([20 I8]).
//
// Positions built here (spike-independent infrastructure):
//
//	1  Recovery      panic -> Internal; outermost so it catches other interceptors
//	2  Tracing       span started before auth, so auth failures are traceable
//	3  Metrics       counts every request, including rejected ones (no tenant_id label)
//	4  Logging       correlation bound as early as possible
//	5+6 Auth+Claims  claim JWT verified — signature, issuer, audience, expiry
//	                 (AuthInterceptor, in claims.go, [ADR-0045])
//	8  Deadline      every RPC requires a bounded deadline ([20 §7], [20 I4])
//	9  Validation    request-shape + idempotency-key ([20 §4.1], [20 I7])
//	   -> handler
//
// [20 §10] lists positions 5 ("Authentication") and 6 ("Claims") separately;
// [ADR-0045] collapses them into ONE interceptor, because verifying a JWT's
// signature/issuer/audience/expiry is a single cryptographic operation over
// one token, not two separable steps. Position 7 (grant-ceiling check) is
// still NOT built: it requires the tenant grant ceiling delivered via
// ConfigurationProvider ([18 §3.4.3], [18 I15]), which does not exist yet —
// a named, open gap ([ADR-0045] D3), not inferred here.
//
// Observability flows EXCLUSIVELY through obs.Facilities. Interceptors 2–4 run
// BEFORE the ExecutionContext is constructed (position 7), so they pass a nil
// ec; obs implementations tolerate that (the edge, pre-auth, has no tenant yet).
// This is deliberate and required by §10's ordering — never a shortcut.

// Interceptors bundles the observability facilities and per-RPC policy the
// interceptor stack needs, and produces the ordered unary and streaming chains.
// It holds no orchestration, planner, or capability-resolution dependency.
type Interceptors struct {
	obs obs.Facilities
	// deadlineCap bounds every RPC's deadline ([20 §7]). One cap for now; a
	// per-method table is an additive change behind this same field.
	deadlineCap time.Duration
	// idempotencyRequired is the set of full method names whose RPC class
	// requires an idempotency key ([20 §4.1]: Create*/Start*/Ingest*/Register*
	// and ResolveApproval). A missing key on one of these is Invalid ([20 I7]).
	idempotencyRequired map[string]bool
	// authConfig is the claim JWT verification policy ([ADR-0045]). The zero
	// value means unconfigured — claims are parsed but not cryptographically
	// verified (AuthConfig's own doc comment).
	authConfig AuthConfig
}

// NewInterceptors constructs the stack. deadlineCap is the maximum a client may
// request ([20 §7]); idempotencyRequired names the methods in §4.1's required
// class; authConfig is the claim JWT verification policy ([ADR-0045],
// NewAuthConfig). All three are supplied by the composition root — this
// adapter defines no policy of its own.
func NewInterceptors(o obs.Facilities, deadlineCap time.Duration, idempotencyRequired map[string]bool, authConfig AuthConfig) *Interceptors {
	if deadlineCap <= 0 {
		deadlineCap = 30 * time.Second
	}
	return &Interceptors{obs: o, deadlineCap: deadlineCap, idempotencyRequired: idempotencyRequired, authConfig: authConfig}
}

// idempotencyKeyed is implemented by every request carrying an idempotency key.
// protoc generates GetIdempotencyKey for any message with that field, so the
// validation interceptor discovers the key structurally, without a per-RPC
// switch.
type idempotencyKeyed interface {
	GetIdempotencyKey() string
}

// --- 1 · Recovery ---------------------------------------------------------

// recoverUnary turns a panic in any inner interceptor or the handler into an
// Internal error ([20 §10 pos 1], [A7]). Outermost, so nothing escapes as a raw
// runtime error and every other interceptor is covered.
func (i *Interceptors) recoverUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				i.obs.Log.Error(ctx, nil, "grpc.panic_recovered")
				err = toStatus(nil, perr.New(perr.Internal, "PANIC_RECOVERED"))
				resp = nil
			}
		}()
		return handler(ctx, req)
	}
}

func (i *Interceptors) recoverStream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if r := recover(); r != nil {
				i.obs.Log.Error(ss.Context(), nil, "grpc.panic_recovered")
				err = toStatus(nil, perr.New(perr.Internal, "PANIC_RECOVERED"))
			}
		}()
		return handler(srv, ss)
	}
}

// --- 2 · Tracing ----------------------------------------------------------

// traceUnary starts a span before authentication so auth failures are traceable
// ([20 §10 pos 2]). The span has no tenant yet (ec is constructed at pos 7), so
// it carries the method name; the correlation set attaches once ec exists.
func (i *Interceptors) traceUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, span := i.obs.Trace.Start(ctx, nil, info.FullMethod)
		defer span.End()
		return handler(ctx, req)
	}
}

func (i *Interceptors) traceStream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, span := i.obs.Trace.Start(ss.Context(), nil, info.FullMethod)
		defer span.End()
		return handler(srv, &ctxStream{ServerStream: ss, ctx: ctx})
	}
}

// --- 3 · Metrics ----------------------------------------------------------

// metricsUnary counts every request, including rejected ones ([20 §10 pos 3]).
// Labels are method and status code ONLY — never tenant_id ([ADR-0033], [23
// §3.6.2, §3.14]): tenant-scoped analytics come from the event stream, not
// metric cardinality.
func (i *Interceptors) metricsUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		i.recordMetric(info.FullMethod, err, start)
		return resp, err
	}
}

func (i *Interceptors) metricsStream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		start := time.Now()
		err := handler(srv, ss)
		i.recordMetric(info.FullMethod, err, start)
		return err
	}
}

func (i *Interceptors) recordMetric(method string, err error, start time.Time) {
	code := status.Code(err).String()
	i.obs.Meter.Count("grpc_requests_total", obs.F("method", method), obs.F("code", code))
	i.obs.Meter.Observe("grpc_request_duration_ms", float64(time.Since(start).Milliseconds()),
		obs.F("method", method), obs.F("code", code))
}

// --- 4 · Logging ----------------------------------------------------------

// logUnary records request completion with correlation bound as early as
// possible ([20 §10 pos 4]). It logs the method and status code — never request
// content ([23 §3.9 prohibited fields], obs is structurally content-free).
func (i *Interceptors) logUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil {
			i.obs.Log.Error(ctx, nil, "grpc.request_failed",
				obs.F("method", info.FullMethod), obs.F("code", status.Code(err).String()))
		} else {
			i.obs.Log.Info(ctx, nil, "grpc.request_ok", obs.F("method", info.FullMethod))
		}
		return resp, err
	}
}

func (i *Interceptors) logStream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		err := handler(srv, ss)
		if err != nil {
			i.obs.Log.Error(ss.Context(), nil, "grpc.stream_failed",
				obs.F("method", info.FullMethod), obs.F("code", status.Code(err).String()))
		} else {
			i.obs.Log.Info(ss.Context(), nil, "grpc.stream_ok", obs.F("method", info.FullMethod))
		}
		return err
	}
}

// --- 8 · Deadline ---------------------------------------------------------

// deadlineUnary rejects a deadline-less request and one whose deadline exceeds
// the cap ([20 §7], [20 I4], [20 §15]). This is the centralized home of the
// enforcement that GetRun previously did at the adapter — same cap, same Invalid
// codes, so observable behavior is identical.
func (i *Interceptors) deadlineUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := i.checkDeadline(ctx); err != nil {
			return nil, toStatus(nil, err)
		}
		return handler(ctx, req)
	}
}

func (i *Interceptors) deadlineStream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := i.checkDeadline(ss.Context()); err != nil {
			return toStatus(nil, err)
		}
		return handler(srv, ss)
	}
}

// checkDeadline is the single deadline rule shared by unary and streaming, so
// the two stacks are behaviorally equivalent by construction.
func (i *Interceptors) checkDeadline(ctx context.Context) error {
	dl, ok := ctx.Deadline()
	if !ok {
		return perr.New(perr.Invalid, "DEADLINE_REQUIRED")
	}
	if time.Until(dl) > i.deadlineCap {
		return perr.New(perr.Invalid, "DEADLINE_EXCEEDS_CAP", perr.I("cap", i.deadlineCap.String()))
	}
	return nil
}

// --- 9 · Validation -------------------------------------------------------

// validateUnary enforces request-shape rules that do not require the handler —
// today, the idempotency key on RPCs in §4.1's required class ([20 §10 pos 9],
// [20 I7]). A missing key is Invalid, never silent best-effort ([20 §4.1]).
// This centralizes the check CreateConversation previously did inline.
//
// Streaming RPCs are read-only in airuntime.v1 (§4.1: Stream needs no key), so
// there is no streaming validation counterpart yet; the position is held by the
// deadline stream interceptor, and this stays additive.
func (i *Interceptors) validateUnary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if i.idempotencyRequired[info.FullMethod] {
			k, ok := req.(idempotencyKeyed)
			if !ok || k.GetIdempotencyKey() == "" {
				return nil, toStatus(nil, perr.New(perr.Invalid, "IDEMPOTENCY_KEY_REQUIRED"))
			}
		}
		return handler(ctx, req)
	}
}

// --- Assembly -------------------------------------------------------------

// UnaryChain returns the unary interceptors outermost-first in the exact order
// of [20 §10]. Positions 5+6 (authentication, claim verification) are one
// interceptor here ([ADR-0045] D4). Position 7 (grant-ceiling check) remains
// the gap between it and the deadline check — a named, open extension
// point pending ConfigurationProvider ([ADR-0045] D3), not built here.
func (i *Interceptors) UnaryChain() []grpc.UnaryServerInterceptor {
	return []grpc.UnaryServerInterceptor{
		i.recoverUnary(),              // 1
		i.traceUnary(),                // 2
		i.metricsUnary(),              // 3
		i.logUnary(),                  // 4
		AuthInterceptor(i.authConfig), // 5+6
		i.deadlineUnary(),             // 8
		i.validateUnary(),             // 9
	}
}

// StreamChain returns the streaming interceptors outermost-first, matching the
// unary order for the positions that apply to streaming, so the two stacks are
// behaviorally equivalent ([20 §5]).
func (i *Interceptors) StreamChain() []grpc.StreamServerInterceptor {
	return []grpc.StreamServerInterceptor{
		i.recoverStream(),                   // 1
		i.traceStream(),                     // 2
		i.metricsStream(),                   // 3
		i.logStream(),                       // 4
		AuthStreamInterceptor(i.authConfig), // 5+6
		i.deadlineStream(),                  // 8
	}
}

// ServerOptions returns the grpc.ServerOptions that install both chains. The
// composition root passes these to grpc.NewServer, so the chain lives in exactly
// one place.
func (i *Interceptors) ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(i.UnaryChain()...),
		grpc.ChainStreamInterceptor(i.StreamChain()...),
	}
}

// ctxStream overrides Context so tracing (and any later ctx-injecting stream
// interceptor) can pass a derived context down the chain.
type ctxStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (c *ctxStream) Context() context.Context { return c.ctx }
