// Package e2e holds the vertical slice ([IMPLEMENTATION-PLAN vertical slice]).
//
// It drives the platform skeleton end to end through a REAL gRPC server over an
// in-memory listener: client call -> auth interceptor -> ExecutionContext ->
// authorization -> transactional persistence -> atomic event emission ->
// observability -> status/response projection. No AI, planner, or capability
// resolution. Uses the conforming public contract ([20], [21]).
package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	"github.com/airuntime/platform/internal/adapter/grpcapi"
	"github.com/airuntime/platform/internal/adapter/store/memory"
	appconv "github.com/airuntime/platform/internal/app/conversation"
	"github.com/airuntime/platform/internal/platform/obs"
)

type harness struct {
	client airuntimev1.ConversationServiceClient
	store  *memory.Store
	stop   func()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	store := memory.New()
	svc := appconv.New(store, obs.NewNoop())

	g := grpc.NewServer(testInterceptors().ServerOptions()...)
	grpcapi.NewConversationServer(svc, memory.NewPlatformAudit(), obs.NewNoop()).Register(g)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = g.Serve(lis) }()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return &harness{
		client: airuntimev1.NewConversationServiceClient(conn),
		store:  store,
		stop:   func() { _ = conn.Close(); g.Stop() },
	}
}

// callCtx builds a call context carrying a claim JWT ([ADR-0045] D1) in the
// x-airuntime-claims metadata key ([20 §9] — NOT authorization, which [20
// §9] reserves for the caller's own service identity, a separate mechanism)
// plus the separate correlation header. It is deadline-free by design: some
// callers wrap it in context.WithTimeout, and one test uses it without a
// deadline to exercise DEADLINE_REQUIRED ([20 I4]). Callers that need a
// successful RPC add a deadline via deadlined() or their own WithTimeout.
//
// The harness always runs with AuthConfig{} (unconfigured, testInterceptors)
// — matching a real deployment before AUTH_JWT_* is set — so the JWT built
// here is deliberately unsigned; verifyClaims trusts its payload without
// checking a signature in that mode, the same level of trust this suite
// exercised before ADR-0045 moved the wire format from individual metadata
// headers to one signed claim JWT.
func callCtx(tenant, subject string, scopes ...string) context.Context {
	pairs := []string{
		"x-airuntime-claims", unverifiedJWT(tenant, subject, scopes),
		"airuntime-correlation", "corr-abc",
	}
	return metadata.AppendToOutgoingContext(context.Background(), pairs...)
}

// unverifiedJWT builds a structurally valid but unsigned claim JWT — three
// dot-separated segments, the middle one base64url-encoded JSON matching
// [ADR-0045]'s jwtClaims shape (tenant, sub, scope). The signature segment
// is empty; it is never checked when AuthConfig is unconfigured.
func unverifiedJWT(tenant, subject string, scopes []string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payloadBytes, err := json.Marshal(struct {
		Tenant string   `json:"tenant"`
		Sub    string   `json:"sub"`
		Scope  []string `json:"scope"`
	}{Tenant: tenant, Sub: subject, Scope: scopes})
	if err != nil {
		panic(err) // marshalling a fixed struct of strings cannot fail
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return header + "." + payload + "."
}

// deadlined wraps a call context with a bounded deadline within the 30s cap, and
// registers cleanup so no cancel is leaked. Every RPC requires a deadline now
// that the interceptor stack enforces it centrally ([20 §7, §10, I4]).
func deadlined(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	t.Cleanup(cancel)
	return dctx
}

func TestVerticalSlice_HappyPath(t *testing.T) {
	h := newHarness(t)
	defer h.stop()

	ctx := deadlined(t, callCtx("tnt_local", "user-1", appconv.ScopeStartConversation))
	resp, err := h.client.CreateConversation(ctx, &airuntimev1.CreateConversationRequest{
		Subject: "hello", IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if resp.GetConversationId() == "" {
		t.Fatal("expected a conversation id")
	}
	if resp.GetState() != airuntimev1.ConversationState_CONVERSATION_STATE_ACTIVE {
		t.Fatalf("state = %v, want ACTIVE", resp.GetState())
	}

	evs := h.store.Events()
	if len(evs) != 1 || evs[0].Type != "conversation.started" || evs[0].TenantID != "tnt_local" || evs[0].Correlation != "corr-abc" {
		t.Fatalf("unexpected outbox: %+v", evs)
	}
}

func TestVerticalSlice_AuthorizationDenied(t *testing.T) {
	h := newHarness(t)
	defer h.stop()

	ctx := deadlined(t, callCtx("tnt_local", "user-underscoped", "conversation.read"))
	_, err := h.client.CreateConversation(ctx, &airuntimev1.CreateConversationRequest{
		Subject: "hi", IdempotencyKey: "idem-2",
	})
	if err == nil {
		t.Fatal("expected a denial")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("non-status error: %v", err)
	}
	if st.Code() != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", st.Code())
	}
	if st.Message() != "" {
		t.Fatalf("status message must be empty ([20 §6]); got %q", st.Message())
	}
	var detail *airuntimev1.ErrorDetail
	for _, d := range st.Details() {
		if ed, ok := d.(*airuntimev1.ErrorDetail); ok {
			detail = ed
		}
	}
	if detail == nil {
		t.Fatal("expected an ErrorDetail")
	}
	if detail.GetClass() != airuntimev1.ErrorClass_ERROR_CLASS_DENIED {
		t.Fatalf("class = %v, want DENIED", detail.GetClass())
	}
	if detail.GetCode() != "SCOPE_REQUIRED" {
		t.Fatalf("code = %q, want SCOPE_REQUIRED", detail.GetCode())
	}
	// The internal-disclosure scope attribute must NOT reach the caller.
	if _, leaked := detail.GetAttributes()["scope"]; leaked {
		t.Fatalf("internal attribute leaked: %+v", detail.GetAttributes())
	}
	if len(h.store.Events()) != 0 {
		t.Fatalf("denied request produced events")
	}
}

func TestVerticalSlice_MissingTenantRejected(t *testing.T) {
	h := newHarness(t)
	defer h.stop()

	ctx := deadlined(t, callCtx("", "user-3", appconv.ScopeStartConversation))
	_, err := h.client.CreateConversation(ctx, &airuntimev1.CreateConversationRequest{
		Subject: "hi", IdempotencyKey: "idem-3",
	})
	if err == nil {
		t.Fatal("expected rejection for missing tenant")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", st.Code())
	}
}

func TestVerticalSlice_MissingIdempotencyKeyIsInvalid(t *testing.T) {
	h := newHarness(t)
	defer h.stop()

	ctx := deadlined(t, callCtx("tnt_local", "user-1", appconv.ScopeStartConversation))
	_, err := h.client.CreateConversation(ctx, &airuntimev1.CreateConversationRequest{Subject: "hi"})
	if err == nil {
		t.Fatal("expected Invalid for missing idempotency_key ([20 §4.1])")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", st.Code())
	}
	var detail *airuntimev1.ErrorDetail
	for _, d := range st.Details() {
		if ed, ok := d.(*airuntimev1.ErrorDetail); ok {
			detail = ed
		}
	}
	if detail == nil || detail.GetCode() != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
}

func TestVerticalSlice_GetRoundTrip(t *testing.T) {
	h := newHarness(t)
	defer h.stop()

	ctx := deadlined(t, callCtx("tnt_local", "user-1", appconv.ScopeStartConversation))
	started, err := h.client.CreateConversation(ctx, &airuntimev1.CreateConversationRequest{
		Subject: "topic", IdempotencyKey: "idem-4",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := h.client.GetConversation(ctx, &airuntimev1.GetConversationRequest{
		ConversationId: started.GetConversationId(),
	})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.GetSubject() != "topic" || got.GetState() != airuntimev1.ConversationState_CONVERSATION_STATE_ACTIVE {
		t.Fatalf("unexpected get: %+v", got)
	}
}
