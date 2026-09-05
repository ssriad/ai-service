package grpcapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func rsaTestKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return key
}

func rsaPublicKeyPEM(t *testing.T, key *rsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal RSA public key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

const testHMACSecret = "test-secret-do-not-use-in-production"

func signedToken(t *testing.T, method jwt.SigningMethod, key any, c jwtClaims) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(method, c).SignedString(key)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return tok
}

func validClaims(issuer, audience string) jwtClaims {
	now := time.Now()
	return jwtClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Audience:  jwt.ClaimStrings{audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
		Tenant: "tnt_a", Scope: []string{"conversation.start"}, AssertedBy: "svc-1",
	}
	// Subject is set per-test via jwtClaims.RegisteredClaims.Subject where needed.
}

func ctxWithClaimToken(token string) context.Context {
	md := metadata.MD{}
	if token != "" {
		md.Set(mdClaims, token)
	}
	return metadata.NewIncomingContext(context.Background(), md)
}

// --- NewAuthConfig -----------------------------------------------------

func TestNewAuthConfig_RejectsNoneAlgorithm(t *testing.T) {
	_, err := NewAuthConfig("none", []byte(testHMACSecret), "iss", "aud")
	if err == nil || perr.AsError(err).Code() != "AUTH_SIGNING_METHOD_NONE_FORBIDDEN" {
		t.Fatalf("expected AUTH_SIGNING_METHOD_NONE_FORBIDDEN, got %v", err)
	}
}

func TestNewAuthConfig_RejectsUnknownMethod(t *testing.T) {
	_, err := NewAuthConfig("NOT-A-REAL-ALGORITHM", []byte(testHMACSecret), "iss", "aud")
	if err == nil || perr.AsError(err).Code() != "AUTH_SIGNING_METHOD_UNKNOWN" {
		t.Fatalf("expected AUTH_SIGNING_METHOD_UNKNOWN, got %v", err)
	}
}

func TestNewAuthConfig_RejectsIncompleteConfig(t *testing.T) {
	cases := []struct {
		name, method, key, issuer, audience string
	}{
		{"no method", "", testHMACSecret, "iss", "aud"},
		{"no key", "HS256", "", "iss", "aud"},
		{"no issuer", "HS256", testHMACSecret, "", "aud"},
		{"no audience", "HS256", testHMACSecret, "iss", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewAuthConfig(c.method, []byte(c.key), c.issuer, c.audience)
			if err == nil || perr.AsError(err).Code() != "AUTH_CONFIG_INCOMPLETE" {
				t.Fatalf("expected AUTH_CONFIG_INCOMPLETE, got %v", err)
			}
		})
	}
}

func TestNewAuthConfig_HMACSucceeds(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "iss", "aud")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.configured() {
		t.Fatal("expected a fully-specified AuthConfig to be configured")
	}
}

func TestNewAuthConfig_RSAInvalidPEMFails(t *testing.T) {
	_, err := NewAuthConfig("RS256", []byte("not a valid PEM key"), "iss", "aud")
	if err == nil || perr.AsError(err).Code() != "AUTH_VERIFICATION_KEY_INVALID" {
		t.Fatalf("expected AUTH_VERIFICATION_KEY_INVALID, got %v", err)
	}
}

// --- verifyClaims: unconfigured ------------------------------------------

func TestVerifyClaims_UnconfiguredNoTokenReturnsEmptyClaims(t *testing.T) {
	c, err := verifyClaims(ctxWithClaimToken(""), AuthConfig{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.tenant != "" || c.subject != "" {
		t.Fatalf("expected empty claims, got %+v", c)
	}
}

func TestVerifyClaims_UnconfiguredParsesWithoutVerifying(t *testing.T) {
	// Signed with a key the (unconfigured) verifier never checks — proves
	// unconfigured mode reads the payload without validating the signature.
	claims := validClaims("any-issuer", "any-audience")
	claims.Subject = "user-1"
	token := signedToken(t, jwt.SigningMethodHS256, []byte("some-other-key-entirely"), claims)

	c, err := verifyClaims(ctxWithClaimToken(token), AuthConfig{})
	if err != nil {
		t.Fatalf("unexpected error in unconfigured mode: %v", err)
	}
	if c.tenant != "tnt_a" || c.subject != "user-1" {
		t.Fatalf("expected claims read from the unverified payload, got %+v", c)
	}
}

func TestVerifyClaims_UnconfiguredMalformedTokenReturnsEmptyClaims(t *testing.T) {
	c, err := verifyClaims(ctxWithClaimToken("not-a-jwt-at-all"), AuthConfig{})
	if err != nil {
		t.Fatalf("expected no error (never rejects when unconfigured), got %v", err)
	}
	if c.tenant != "" {
		t.Fatalf("expected empty claims for a structurally invalid token, got %+v", c)
	}
}

// --- verifyClaims: configured ---------------------------------------------

func TestVerifyClaims_ConfiguredValidSignatureSucceeds(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("airuntime", "airuntime-api")
	claims.Subject = "user-1"
	token := signedToken(t, jwt.SigningMethodHS256, []byte(testHMACSecret), claims)

	c, err := verifyClaims(ctxWithClaimToken(token), cfg)
	if err != nil {
		t.Fatalf("expected a validly-signed, correctly-addressed token to verify, got %v", err)
	}
	if c.tenant != "tnt_a" || c.subject != "user-1" || len(c.scopes) != 1 || c.scopes[0] != "conversation.start" {
		t.Fatalf("expected claims to round-trip, got %+v", c)
	}
}

func TestVerifyClaims_ConfiguredMissingTokenIsRejected(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	_, err = verifyClaims(ctxWithClaimToken(""), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_TOKEN_MISSING" {
		t.Fatalf("expected CLAIM_TOKEN_MISSING when configured but no token is sent, got %v", err)
	}
}

func TestVerifyClaims_ConfiguredWrongSignatureIsRejected(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("airuntime", "airuntime-api")
	token := signedToken(t, jwt.SigningMethodHS256, []byte("wrong-secret"), claims)

	_, err = verifyClaims(ctxWithClaimToken(token), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_VERIFICATION_FAILED" {
		t.Fatalf("expected CLAIM_VERIFICATION_FAILED for a wrong signature, got %v", err)
	}
}

func TestVerifyClaims_ConfiguredWrongIssuerIsRejected(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("someone-else", "airuntime-api")
	token := signedToken(t, jwt.SigningMethodHS256, []byte(testHMACSecret), claims)

	_, err = verifyClaims(ctxWithClaimToken(token), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_VERIFICATION_FAILED" {
		t.Fatalf("expected CLAIM_VERIFICATION_FAILED for a wrong issuer, got %v", err)
	}
}

func TestVerifyClaims_ConfiguredWrongAudienceIsRejected(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("airuntime", "someone-elses-api")
	token := signedToken(t, jwt.SigningMethodHS256, []byte(testHMACSecret), claims)

	_, err = verifyClaims(ctxWithClaimToken(token), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_VERIFICATION_FAILED" {
		t.Fatalf("expected CLAIM_VERIFICATION_FAILED for a wrong audience, got %v", err)
	}
}

func TestVerifyClaims_ConfiguredExpiredTokenIsRejected(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("airuntime", "airuntime-api")
	claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Hour))
	token := signedToken(t, jwt.SigningMethodHS256, []byte(testHMACSecret), claims)

	_, err = verifyClaims(ctxWithClaimToken(token), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_VERIFICATION_FAILED" {
		t.Fatalf("expected CLAIM_VERIFICATION_FAILED for an expired token, got %v", err)
	}
}

func TestVerifyClaims_ConfiguredMissingExpiryIsRejected(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("airuntime", "airuntime-api")
	claims.ExpiresAt = nil // no expiry at all
	token := signedToken(t, jwt.SigningMethodHS256, []byte(testHMACSecret), claims)

	_, err = verifyClaims(ctxWithClaimToken(token), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_VERIFICATION_FAILED" {
		t.Fatalf("expected CLAIM_VERIFICATION_FAILED for a token with no expiry ([ADR-0045] WithExpirationRequired), got %v", err)
	}
}

// TestVerifyClaims_ConfiguredAlgorithmConfusionIsRejected proves the
// RS256-to-HS256 key-confusion defense: a token claiming HS256 (so it could
// be verified using the deployment's own public-key bytes AS an HMAC
// secret, if the algorithm weren't pinned) is rejected when the deployment
// is configured for RS256.
func TestVerifyClaims_ConfiguredAlgorithmConfusionIsRejected(t *testing.T) {
	priv := rsaTestKey(t)
	cfg, err := NewAuthConfig("RS256", rsaPublicKeyPEM(t, priv), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	claims := validClaims("airuntime", "airuntime-api")
	// Signed HS256 using the RSA public key's PEM bytes AS an HMAC secret —
	// exactly the confusion attack WithValidMethods exists to prevent.
	token := signedToken(t, jwt.SigningMethodHS256, rsaPublicKeyPEM(t, priv), claims)

	_, err = verifyClaims(ctxWithClaimToken(token), cfg)
	if err == nil || perr.AsError(err).Code() != "CLAIM_VERIFICATION_FAILED" {
		t.Fatalf("expected CLAIM_VERIFICATION_FAILED for an algorithm-confusion attempt, got %v", err)
	}
}

// --- AuthInterceptor / AuthStreamInterceptor: the gRPC-level wrapping ------

func TestAuthInterceptor_RejectsBeforeHandlerRuns(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	handlerCalled := false
	handler := func(ctx context.Context, req any) (any, error) {
		handlerCalled = true
		return "ok", nil
	}

	_, err = AuthInterceptor(cfg)(ctxWithClaimToken(""), nil, nil, handler)
	if err == nil {
		t.Fatal("expected a missing-token rejection")
	}
	if handlerCalled {
		t.Fatal("expected the handler NOT to run when claim verification fails ([ADR-0000 P8] fail closed)")
	}
}

func TestAuthInterceptor_PopulatesContextOnSuccess(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	c := validClaims("airuntime", "airuntime-api")
	c.Subject = "user-1"
	token := signedToken(t, jwt.SigningMethodHS256, []byte(testHMACSecret), c)

	var gotClaims claims
	handler := func(ctx context.Context, req any) (any, error) {
		gotClaims, _ = ctx.Value(claimsKey{}).(claims)
		return "ok", nil
	}

	_, err = AuthInterceptor(cfg)(ctxWithClaimToken(token), nil, nil, handler)
	if err != nil {
		t.Fatalf("expected the handler to run, got error: %v", err)
	}
	if gotClaims.tenant != "tnt_a" || gotClaims.subject != "user-1" {
		t.Fatalf("expected the handler to see verified claims via claimsKey{}, got %+v", gotClaims)
	}
}

// fakeServerStreamCarryingCtx is the minimal grpc.ServerStream this test
// needs: a Context() override, mirroring test/e2e's own harness pattern for
// a fake stream.
type fakeServerStreamCarryingCtx struct {
	grpc.ServerStream
	ctx context.Context
}

func (f *fakeServerStreamCarryingCtx) Context() context.Context { return f.ctx }

func TestAuthStreamInterceptor_RejectsBeforeHandlerRuns(t *testing.T) {
	cfg, err := NewAuthConfig("HS256", []byte(testHMACSecret), "airuntime", "airuntime-api")
	if err != nil {
		t.Fatal(err)
	}
	handlerCalled := false
	handler := func(srv any, stream grpc.ServerStream) error {
		handlerCalled = true
		return nil
	}

	err = AuthStreamInterceptor(cfg)(nil, &fakeServerStreamCarryingCtx{ctx: ctxWithClaimToken("")}, nil, handler)
	if err == nil {
		t.Fatal("expected a missing-token rejection")
	}
	if handlerCalled {
		t.Fatal("expected the handler NOT to run when claim verification fails")
	}
}
