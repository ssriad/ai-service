// Package recovery holds the relay + replay recovery tests. They run a REAL
// embedded NATS JetStream server in-process — genuine broker semantics (msg-id
// dedup, ordered delivery, durable storage), not a mock — so the at-least-once
// and effective-once guarantees are verified against the actual behaviour the
// production adapter relies on ([ADR-0032]).
package recovery

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// startJetStream boots an embedded NATS server with JetStream on a random port
// and returns a connected JetStream context.
func startJetStream(t *testing.T) (jetstream.JetStream, *nats.Conn) {
	t.Helper()
	dir := t.TempDir()
	opts := &server.Options{
		Port:      -1, // random free port
		JetStream: true,
		StoreDir:  dir,
	}
	srv, err := server.NewServer(opts)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS not ready")
	}
	t.Cleanup(srv.Shutdown)

	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js, nc
}

// streamMsgCount returns how many messages the stream currently stores.
func streamMsgCount(t *testing.T, js jetstream.JetStream, name string) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, name)
	if err != nil {
		t.Fatalf("stream lookup: %v", err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return info.State.Msgs
}
