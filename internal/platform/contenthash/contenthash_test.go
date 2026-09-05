package contenthash

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func TestDigest_DeterministicForSameTenantAndContent(t *testing.T) {
	d1, err := Digest(shared.TenantID("tnt_a"), []byte("hello world"))
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Digest(shared.TenantID("tnt_a"), []byte("hello world"))
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("expected the same tenant+content to produce the same digest, got %q and %q", d1, d2)
	}
}

// TestDigest_DifferentTenantsProduceDifferentDigests is the core property
// [18 §8 Q1] requires: a Zone-2 holder with cross-tenant access must not be
// able to compare raw digests to learn that two tenants sent identical
// content.
func TestDigest_DifferentTenantsProduceDifferentDigests(t *testing.T) {
	da, err := Digest(shared.TenantID("tnt_a"), []byte("identical prompt"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := Digest(shared.TenantID("tnt_b"), []byte("identical prompt"))
	if err != nil {
		t.Fatal(err)
	}
	if da == db {
		t.Fatal("expected different tenants to produce different digests for byte-identical content — unsalted correlation is exactly what this package prevents")
	}
}

func TestDigest_DifferentContentProducesDifferentDigests(t *testing.T) {
	d1, err := Digest(shared.TenantID("tnt_a"), []byte("prompt one"))
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Digest(shared.TenantID("tnt_a"), []byte("prompt two"))
	if err != nil {
		t.Fatal(err)
	}
	if d1 == d2 {
		t.Fatal("expected different content to produce different digests")
	}
}

func TestDigest_RequiresTenant(t *testing.T) {
	_, err := Digest(shared.TenantID(""), []byte("content"))
	if err == nil || perr.AsError(err).Code() != "CONTENTHASH_TENANT_REQUIRED" {
		t.Fatalf("expected CONTENTHASH_TENANT_REQUIRED, got %v", err)
	}
}

func TestDigest_IsHexEncodedSHA256HMACLength(t *testing.T) {
	d, err := Digest(shared.TenantID("tnt_a"), []byte("content"))
	if err != nil {
		t.Fatal(err)
	}
	// SHA-256 is 32 bytes; hex-encoded, that is 64 characters.
	if len(d) != 64 {
		t.Fatalf("expected a 64-character hex digest, got %d characters: %q", len(d), d)
	}
}
