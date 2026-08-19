// Package grpcapi is the inbound gRPC transport adapter (L4, [03 §3.1], [04]).
//
// It implements the generated ConversationService and owns the two edge
// translations that must happen exactly once:
//
//  1. Verified transport claims -> ExecutionContext ([ADR-0012 §7]). Identity
//     and authorization arrive in request metadata, verified upstream by the
//     consuming application; the auth interceptor extracts them and the server
//     constructs the ExecutionContext. This adapter is the ONLY caller of
//     execctx.Root.
//
//  2. Structured error -> gRPC status ([20 §6], [A7 §3.4]). A *perr.Error maps
//     to a status code and an empty message, plus one ErrorDetail carrying the
//     class, code, and attributes filtered to public and tenant disclosure.
package grpcapi

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Metadata keys carrying the consuming application's verified claims. gRPC
// lowercases metadata keys; these constants are the canonical spelling.
const (
	mdTenant      = "airuntime-tenant"
	mdSubject     = "airuntime-subject"
	mdScope       = "airuntime-scope" // repeated: one entry per scope
	mdAssertedBy  = "airuntime-asserted-by"
	mdCorrelation = "airuntime-correlation"
)

// claims are the transport-verified assertions extracted from metadata. They
// are not a wire message: identity is a property of the call, not of the
// operation payload ([18 §3.4]).
type claims struct {
	tenant      string
	subject     string
	scopes      []string
	assertedBy  string
	correlation string
}

type claimsKey struct{}

// AuthInterceptor extracts claims from incoming metadata and stashes them in
// the context. It is purely extractive: it never rejects, because the platform
// trusts the consumer's upstream authentication. Absent claims surface as a
// tenant-precondition failure downstream, mapped to a status like any other.
func AuthInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx = context.WithValue(ctx, claimsKey{}, extractClaims(ctx))
		return handler(ctx, req)
	}
}

func extractClaims(ctx context.Context) claims {
	md, _ := metadata.FromIncomingContext(ctx)
	first := func(k string) string {
		if v := md.Get(k); len(v) > 0 {
			return v[0]
		}
		return ""
	}
	return claims{
		tenant:      first(mdTenant),
		subject:     first(mdSubject),
		scopes:      md.Get(mdScope),
		assertedBy:  first(mdAssertedBy),
		correlation: first(mdCorrelation),
	}
}

// contextFrom performs the one sanctioned execctx.Root call, from the claims
// the interceptor placed in the context.
func contextFrom(ctx context.Context) (*execctx.ExecutionContext, error) {
	c, _ := ctx.Value(claimsKey{}).(claims)
	return execctx.Root(execctx.Config{
		Tenant: shared.TenantID(c.tenant),
		Principal: shared.Principal{
			Subject:    c.subject,
			Scopes:     c.scopes,
			AssertedBy: c.assertedBy,
		},
		Correlation: c.correlation,
	})
}

// AuthStreamInterceptor is the server-streaming counterpart of AuthInterceptor:
// it extracts claims from the stream's incoming metadata and makes them
// available to the handler via a wrapped stream context. Server-streaming RPCs
// (StreamRun) do not run the unary interceptor, so this is required for them.
func AuthStreamInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := context.WithValue(ss.Context(), claimsKey{}, extractClaims(ss.Context()))
		return handler(srv, &claimsStream{ServerStream: ss, ctx: ctx})
	}
}

// claimsStream overrides Context so the handler sees the claims-bearing context.
type claimsStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (c *claimsStream) Context() context.Context { return c.ctx }
