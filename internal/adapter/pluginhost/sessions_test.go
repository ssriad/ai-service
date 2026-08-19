package pluginhost

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func testECWithSubject(t *testing.T, subject string) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt", Principal: shared.Principal{Subject: subject}})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

func TestInMemorySessions_BeginThenGetRoundTrips(t *testing.T) {
	s := NewInMemorySessions()
	ec := testECWithSubject(t, "p1")

	s.Begin("instance-1", ec)

	got, ok := s.Get("instance-1")
	if !ok {
		t.Fatal("expected a session for instance-1")
	}
	if got.Context.Principal().Subject != "p1" {
		t.Fatalf("subject = %q, want p1", got.Context.Principal().Subject)
	}
}

func TestInMemorySessions_GetUnknownInstanceReturnsFalse(t *testing.T) {
	s := NewInMemorySessions()
	if _, ok := s.Get("never-began"); ok {
		t.Fatal("expected no session for an instance that never began one")
	}
}

func TestInMemorySessions_EndRemovesTheSession(t *testing.T) {
	s := NewInMemorySessions()
	s.Begin("instance-1", testECWithSubject(t, "p1"))
	s.End("instance-1")

	if _, ok := s.Get("instance-1"); ok {
		t.Fatal("expected no session after End")
	}
}

func TestInMemorySessions_BeginOverwritesAPriorSession(t *testing.T) {
	s := NewInMemorySessions()
	s.Begin("instance-1", testECWithSubject(t, "p1"))
	s.Begin("instance-1", testECWithSubject(t, "p2"))

	got, ok := s.Get("instance-1")
	if !ok {
		t.Fatal("expected a session")
	}
	if got.Context.Principal().Subject != "p2" {
		t.Fatalf("subject = %q, want p2 (the later Begin must win)", got.Context.Principal().Subject)
	}
}

func TestInMemorySessions_DistinctInstancesAreIndependent(t *testing.T) {
	s := NewInMemorySessions()
	s.Begin("instance-1", testECWithSubject(t, "p1"))
	s.Begin("instance-2", testECWithSubject(t, "p2"))

	got1, _ := s.Get("instance-1")
	got2, _ := s.Get("instance-2")
	if got1.Context.Principal().Subject != "p1" || got2.Context.Principal().Subject != "p2" {
		t.Fatal("sessions for different instances must not interfere with each other")
	}
}

var _ SessionStore = (*InMemorySessions)(nil)
