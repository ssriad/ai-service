package lifecycle

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func digest(manifest string) []byte {
	sum := sha256.Sum256([]byte(manifest))
	return sum[:]
}

func TestEd25519Verifier_ValidSignatureFromTrustedPublisherPasses(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	d := digest("manifest-v1")
	sig := ed25519.Sign(priv, d)

	err = v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "acme", ManifestDigest: d, Signature: sig,
	})
	if err != nil {
		t.Fatalf("expected a valid signature from a trusted publisher to pass, got %v", err)
	}
}

func TestEd25519Verifier_UntrustedPublisherIsRejected(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	d := digest("manifest-v1")
	sig := ed25519.Sign(priv, d)

	err = v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "someone-else", ManifestDigest: d, Signature: sig,
	})
	if err == nil || perr.AsError(err).Code() != "PLUGIN_PUBLISHER_NOT_TRUSTED" {
		t.Fatalf("expected PLUGIN_PUBLISHER_NOT_TRUSTED, got %v", err)
	}
}

func TestEd25519Verifier_EmptyTrustPolicyRejectsEverything(t *testing.T) {
	v := NewEd25519Verifier(nil)
	err := v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "acme", ManifestDigest: digest("m"), Signature: []byte("sig"),
	})
	if err == nil || perr.AsError(err).Code() != "PLUGIN_PUBLISHER_NOT_TRUSTED" {
		t.Fatalf("expected PLUGIN_PUBLISHER_NOT_TRUSTED for an empty trust policy (fail closed), got %v", err)
	}
}

func TestEd25519Verifier_UnsignedIsRejected(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	err = v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "acme", ManifestDigest: digest("m"),
	})
	if err == nil || perr.AsError(err).Code() != "PLUGIN_UNSIGNED" {
		t.Fatalf("expected PLUGIN_UNSIGNED for a missing signature, got %v", err)
	}
}

func TestEd25519Verifier_MissingDigestIsRejected(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	sig := ed25519.Sign(priv, digest("m"))
	err = v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "acme", Signature: sig,
	})
	if err == nil || perr.AsError(err).Code() != "PLUGIN_UNSIGNED" {
		t.Fatalf("expected PLUGIN_UNSIGNED for a missing manifest digest, got %v", err)
	}
}

// TestEd25519Verifier_TamperedManifestIsRejected proves [05 §3.12.2]'s
// "manifest hash covered by the signature — manifest cannot be altered
// post-signing": a signature valid for one digest must not verify against a
// different one.
func TestEd25519Verifier_TamperedManifestIsRejected(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	sig := ed25519.Sign(priv, digest("manifest-v1"))
	err = v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "acme", ManifestDigest: digest("manifest-v1-tampered"), Signature: sig,
	})
	if err == nil || perr.AsError(err).Code() != "PLUGIN_SIGNATURE_INVALID" {
		t.Fatalf("expected PLUGIN_SIGNATURE_INVALID for a digest mismatch, got %v", err)
	}
}

func TestEd25519Verifier_WrongKeyIsRejected(t *testing.T) {
	_, wrongPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rightPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: rightPub}})

	d := digest("manifest-v1")
	sig := ed25519.Sign(wrongPriv, d) // signed with a DIFFERENT key than the one trusted for "acme"

	err = v.Verify(context.Background(), testEC(t), ports.Provenance{
		PublisherIdentity: "acme", ManifestDigest: d, Signature: sig,
	})
	if err == nil || perr.AsError(err).Code() != "PLUGIN_SIGNATURE_INVALID" {
		t.Fatalf("expected PLUGIN_SIGNATURE_INVALID for a signature from an untrusted key, got %v", err)
	}
}
