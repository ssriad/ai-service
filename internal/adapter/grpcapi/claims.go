// Package grpcapi is the inbound gRPC transport adapter (L4, [03 §3.1], [04]).
//
// It implements the generated ConversationService and owns the two edge
// translations that must happen exactly once:
//
//  1. Verified transport claims -> ExecutionContext ([ADR-0012 §7],
//     [ADR-0045], [20 §9]). The end-user claim set (tenant, subject, granted
//     scopes) arrives as a consumer-signed JWT in the "x-airuntime-claims"
//     metadata key ([20 §9] — NOT "authorization", which [20 §9] reserves
//     for the CALLER's own service identity, mTLS or a service JWT
//     authenticating the consuming application, a separate mechanism this
//     increment does not build). The auth interceptor verifies the claim
//     JWT's signature, issuer, audience, and expiry, then the server
//     constructs the ExecutionContext from the verified claims. This
//     adapter is the ONLY caller of execctx.Root.
//
//  2. Structured error -> gRPC status ([20 §6], [A7 §3.4]). A *perr.Error maps
//     to a status code and an empty message, plus one ErrorDetail carrying the
//     class, code, and attributes filtered to public and tenant disclosure.
package grpcapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// Metadata keys ([20 §9]'s table, normative). mdClaims carries the
// consumer-signed claim JWT as a raw token value — no "Bearer " prefix,
// since that is an authorization-header convention and this is a distinct,
// custom key ([20 §9.1] "Tenant is never a separate header": tenant lives
// ONLY inside this signed value). mdAuthorization is reserved by [20 §9]
// for the caller's own service identity (mTLS-bound token or service JWT,
// [18 §3.3]) — a separate, still-unbuilt mechanism this file does not
// touch; it is named here only so its reservation is visible in one place.
// mdCorrelation is unaffected by [ADR-0045] — correlation is not a
// security-bearing claim ([17 §3.4]), so it stays a plain metadata field
// rather than moving into the signed payload.
const (
	mdClaims        = "x-airuntime-claims"
	mdAuthorization = "authorization" // reserved for caller service identity — NOT used here
	mdCorrelation   = "airuntime-correlation"
)

// claims are the transport-verified assertions extracted from the claim
// JWT. They are not a wire message: identity is a property of the call, not
// of the operation payload ([18 §3.4]).
type claims struct {
	tenant      string
	subject     string
	scopes      []string
	assertedBy  string
	correlation string
}

type claimsKey struct{}

// jwtClaims is the claim JWT's payload shape ([ADR-0045] D1): standard
// registered claims (iss, sub, aud, exp, iat) plus the platform's own
// tenant/scope/asserted_by fields, which have no registered-claim
// equivalent.
type jwtClaims struct {
	jwt.RegisteredClaims
	Tenant     string   `json:"tenant"`
	Scope      []string `json:"scope"`
	AssertedBy string   `json:"asserted_by"`
}

// AuthConfig is the deployment's JWT verification policy ([ADR-0045] D2) —
// a composition-root input (constructed by NewAuthConfig from deployment
// configuration in cmd/airuntime), never ConfigurationProvider
// (tenant-scoped, does not exist yet, [ADR-0000 P19]).
//
// The zero value means UNCONFIGURED: claims are parsed out of the JWT but
// its signature is NOT checked — the same trust level this interceptor has
// always operated under, now over the new wire format rather than a
// silently weaker check ([ADR-0045] D2 "absence, not a disabled flag").
type AuthConfig struct {
	method   jwt.SigningMethod
	key      any // []byte for HMAC; *rsa.PublicKey / *ecdsa.PublicKey / ed25519.PublicKey otherwise
	issuer   string
	audience string
}

// NewAuthConfig resolves a deployment's signing-method name and raw key
// material into a verification policy ([ADR-0045] D2). method is a
// JWT-registered algorithm name (HS256/HS384/HS512, RS256/RS384/RS512,
// PS256/PS384/PS512, ES256/ES384/ES512, EdDSA) — "none" is refused
// unconditionally regardless of what an operator configures, since it is a
// well-known JWT downgrade vector, not a legitimate choice among equals.
// keyMaterial is the raw HMAC secret for an HS* method, or a PEM-encoded
// public key for every other family. All four arguments are required —
// there is no partially-configured state, matching pluginTLSConfig's own
// all-or-nothing validation in cmd/airuntime/config.go.
func NewAuthConfig(method string, keyMaterial []byte, issuer, audience string) (AuthConfig, error) {
	if method == "" || len(keyMaterial) == 0 || issuer == "" || audience == "" {
		return AuthConfig{}, perr.New(perr.Invalid, "AUTH_CONFIG_INCOMPLETE")
	}
	if strings.EqualFold(method, "none") {
		return AuthConfig{}, perr.New(perr.Invalid, "AUTH_SIGNING_METHOD_NONE_FORBIDDEN")
	}
	m := jwt.GetSigningMethod(method)
	if m == nil {
		return AuthConfig{}, perr.New(perr.Invalid, "AUTH_SIGNING_METHOD_UNKNOWN", perr.I("method", method))
	}
	key, err := resolveVerificationKey(m, keyMaterial)
	if err != nil {
		return AuthConfig{}, err
	}
	return AuthConfig{method: m, key: key, issuer: issuer, audience: audience}, nil
}

// resolveVerificationKey turns raw key material into the type golang-jwt's
// Keyfunc must return for the given signing method family — []byte for
// HMAC (a shared secret), a parsed public key for every asymmetric family.
func resolveVerificationKey(m jwt.SigningMethod, keyMaterial []byte) (any, error) {
	switch m.(type) {
	case *jwt.SigningMethodHMAC:
		return keyMaterial, nil
	case *jwt.SigningMethodRSA, *jwt.SigningMethodRSAPSS:
		k, err := jwt.ParseRSAPublicKeyFromPEM(keyMaterial)
		if err != nil {
			return nil, perr.New(perr.Invalid, "AUTH_VERIFICATION_KEY_INVALID")
		}
		return k, nil
	case *jwt.SigningMethodECDSA:
		k, err := jwt.ParseECPublicKeyFromPEM(keyMaterial)
		if err != nil {
			return nil, perr.New(perr.Invalid, "AUTH_VERIFICATION_KEY_INVALID")
		}
		return k, nil
	case *jwt.SigningMethodEd25519:
		k, err := jwt.ParseEdPublicKeyFromPEM(keyMaterial)
		if err != nil {
			return nil, perr.New(perr.Invalid, "AUTH_VERIFICATION_KEY_INVALID")
		}
		return k, nil
	default:
		return nil, perr.New(perr.Invalid, "AUTH_SIGNING_METHOD_UNSUPPORTED", perr.I("method", m.Alg()))
	}
}

func (c AuthConfig) configured() bool { return c.method != nil }

// AuthInterceptor extracts and verifies claims from the incoming claim JWT
// ([ADR-0045], [20 §10] positions 5+6 collapsed into one cryptographic
// check). When cfg is configured, an invalid signature, wrong
// issuer/audience, expired, or missing token is rejected with
// Unauthenticated BEFORE the handler runs ([ADR-0000 P8] fail closed).
// When cfg is unconfigured, claims are parsed but never verified — see
// AuthConfig's own doc comment.
func AuthInterceptor(cfg AuthConfig) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		c, err := verifyClaims(ctx, cfg)
		if err != nil {
			return nil, toStatus(nil, err)
		}
		ctx = context.WithValue(ctx, claimsKey{}, c)
		return handler(ctx, req)
	}
}

// verifyClaims is AuthInterceptor's core: extract the claim JWT from
// mdClaims ([20 §9]), then either trust its payload as-is (unconfigured) or
// cryptographically verify it (configured). correlation is read
// separately — it is not part of the JWT ([ADR-0045] D1).
func verifyClaims(ctx context.Context, cfg AuthConfig) (claims, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	correlation := mdFirst(md, mdCorrelation)

	token := mdFirst(md, mdClaims)

	if !cfg.configured() {
		// Unconfigured: an absent token is the same "never rejects" state
		// this interceptor has always had — empty claims, no error.
		if token == "" {
			return claims{correlation: correlation}, nil
		}
		c := parseUnverified(token)
		c.correlation = correlation
		return c, nil
	}

	// Configured: a missing token is a rejection, not silent absence — the
	// deployment has opted into verification, so "no claim to verify" is a
	// failure of the same kind as an invalid one ([ADR-0000 P8] fail closed).
	if token == "" {
		return claims{}, perr.New(perr.Unauthenticated, "CLAIM_TOKEN_MISSING")
	}

	parsed, err := jwt.ParseWithClaims(token, &jwtClaims{}, func(*jwt.Token) (any, error) {
		return cfg.key, nil
	},
		// WithValidMethods pins the algorithm the TOKEN may declare to
		// exactly the one this deployment is configured for — without it,
		// a token could name a different algorithm than cfg.method and
		// have that name interpreted against cfg.key regardless (the
		// classic RS256-to-HS256 key-confusion attack: a public key
		// mistaken for an HMAC secret).
		jwt.WithValidMethods([]string{cfg.method.Alg()}),
		jwt.WithIssuer(cfg.issuer),
		jwt.WithAudience(cfg.audience),
		jwt.WithExpirationRequired(),
	)
	if err != nil || parsed == nil || !parsed.Valid {
		return claims{}, perr.New(perr.Unauthenticated, "CLAIM_VERIFICATION_FAILED")
	}
	jc, ok := parsed.Claims.(*jwtClaims)
	if !ok {
		return claims{}, perr.New(perr.Unauthenticated, "CLAIM_VERIFICATION_FAILED")
	}
	return claims{
		tenant: jc.Tenant, subject: jc.Subject, scopes: jc.Scope,
		assertedBy: jc.AssertedBy, correlation: correlation,
	}, nil
}

// parseUnverified decodes a JWT's claims WITHOUT checking its signature —
// used only when AuthConfig is unconfigured ([ADR-0045] D2). This
// deliberately does NOT call jwt.ParseWithClaims, which always verifies a
// signature against whatever the keyFunc returns: the absence of
// verification must look like absence in the code — a plain segment
// decode — not like a permissively configured verifying parser that could
// later be mistaken for a real check. Any structural failure (not three
// dot-separated segments, invalid base64, invalid JSON) returns an empty
// claims{} rather than an error — the same "never rejects when
// unconfigured" behavior this interceptor has always had; an empty tenant
// surfaces downstream as the usual tenant-precondition failure.
func parseUnverified(token string) claims {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims{}
	}
	var jc jwtClaims
	if err := json.Unmarshal(payload, &jc); err != nil {
		return claims{}
	}
	return claims{tenant: jc.Tenant, subject: jc.Subject, scopes: jc.Scope, assertedBy: jc.AssertedBy}
}

func mdFirst(md metadata.MD, key string) string {
	if v := md.Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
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

// auditedContext wraps contextFrom with the [23 §3.8] "Authentication and
// authorization decisions, including denials" audit obligation for the ONE
// denial contextFrom can itself produce: no tenant claim resolved at all
// ([01 I31] execctx.Root refuses to construct a context in that case). Every
// RunServer/ConversationServer handler calls this instead of contextFrom
// directly, so the audit write cannot be forgotten at a call site ([18
// §3.13.2] "the same structural move that made telemetry structural" —
// centralizing the call, not trusting each handler to remember it). There is
// no tenant to bind a tenant-scoped audit_records row to, so this always
// goes to platform_audit_records via execctx.System, carrying whatever
// claims WERE present (subject/scopes/correlation can be non-empty even
// when the tenant claim itself is missing or empty).
func auditedContext(ctx context.Context, w ports.PlatformAuditWriter, o obs.Facilities, method string) (*execctx.ExecutionContext, error) {
	ec, err := contextFrom(ctx)
	if err == nil {
		return ec, nil
	}

	c, _ := ctx.Value(claimsKey{}).(claims)
	sysEC := execctx.System(execctx.Config{
		Principal:   shared.Principal{Subject: c.subject, Scopes: c.scopes, AssertedBy: c.assertedBy},
		Correlation: c.correlation,
	})
	auditErr := w.Record(ctx, sysEC, audit.PlatformRecord{
		ID:            ids.New("aud"),
		EventType:     audit.EventAuthDecision,
		Actor:         audit.Actor{Subject: c.subject, AssertedBy: c.assertedBy},
		Decision:      audit.Deny,
		Resource:      map[string]string{"rpc": method},
		Detail:        map[string]string{"reason": perr.AsError(err).Code()},
		CorrelationID: c.correlation,
		OccurredAt:    sysEC.Clock().Now(),
	})
	if auditErr != nil {
		// [23 §3.8] "audit write fails -> fail the operation" — but the
		// operation here was ALREADY denied (no tenant resolved); there is
		// no not-yet-taken action left to gate, only the original denial to
		// return. Logging is the best available signal short of a second,
		// unrelated failure mode.
		o.Log.Error(ctx, sysEC, "grpcapi.audit_write_failed", obs.F("rpc", method))
	}
	return nil, err
}

// AuthStreamInterceptor is the server-streaming counterpart of AuthInterceptor:
// it verifies claims from the stream's incoming metadata and makes them
// available to the handler via a wrapped stream context. Server-streaming RPCs
// (StreamRun) do not run the unary interceptor, so this is required for them.
func AuthStreamInterceptor(cfg AuthConfig) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		c, err := verifyClaims(ss.Context(), cfg)
		if err != nil {
			return toStatus(nil, err)
		}
		ctx := context.WithValue(ss.Context(), claimsKey{}, c)
		return handler(srv, &claimsStream{ServerStream: ss, ctx: ctx})
	}
}

// claimsStream overrides Context so the handler sees the claims-bearing context.
type claimsStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (c *claimsStream) Context() context.Context { return c.ctx }
