// Package stream is the streaming infrastructure adapter (L4): an in-process
// fan-out of committed graph nodes to live subscribers, and the unified node
// source that combines catch-up with live delivery.
//
// It carries ONLY committed nodes — the store hands them here strictly after
// commit ([16 §3.1.2, I1]) — and it never inspects or transforms them; the
// single projection lives in the domain ([16 §3.1.2]). Graded backpressure,
// drain-rate eviction, and Redis resume buffers ([16 §3.5, §3.6]) are deferred;
// this hub bounds each subscriber buffer ([16 I8]) and, on overflow, ends that
// subscription so the client resumes from its last sequence — a correctness
// floor, not the eviction policy.
package stream

import (
	"sync"

	"github.com/airuntime/platform/internal/domain/execution"
)

type subKey struct{ tenant, run string }

// Hub fans committed nodes out to per-run subscribers. It implements
// ports.GraphCommitObserver (NodesCommitted) structurally.
type Hub struct {
	mu     sync.Mutex
	subs   map[subKey]map[*Subscription]struct{}
	buffer int
}

// NewHub returns a hub whose per-subscriber buffer holds `buffer` nodes.
func NewHub(buffer int) *Hub {
	if buffer <= 0 {
		buffer = 256
	}
	return &Hub{subs: make(map[subKey]map[*Subscription]struct{}), buffer: buffer}
}

// NodesCommitted delivers post-commit nodes to matching subscribers. It never
// blocks the calling (committing) goroutine: a full subscriber buffer means the
// subscriber lagged, and that subscription is closed rather than stalling the
// writer or growing without bound ([16 I8]).
func (h *Hub) NodesCommitted(nodes []execution.Node) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range nodes {
		for s := range h.subs[subKey{n.TenantID, n.RunID}] {
			if s.closed {
				continue
			}
			select {
			case s.ch <- n:
			default:
				s.lagged = true
				s.closeLocked()
			}
		}
	}
}

// Subscribe registers a live subscription for a run. Subscribe before taking a
// catch-up snapshot so no post-snapshot commit is missed at the seam.
func (h *Hub) Subscribe(tenant, run string) *Subscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := subKey{tenant, run}
	s := &Subscription{hub: h, key: key, ch: make(chan execution.Node, h.buffer)}
	if h.subs[key] == nil {
		h.subs[key] = make(map[*Subscription]struct{})
	}
	h.subs[key][s] = struct{}{}
	return s
}

// Subscription is a live feed of committed nodes for one run.
type Subscription struct {
	hub    *Hub
	key    subKey
	ch     chan execution.Node
	lagged bool
	closed bool
}

// C is the receive channel; it is closed when the subscription ends.
func (s *Subscription) C() <-chan execution.Node { return s.ch }

// Lagged reports whether the subscription was closed because it fell behind.
func (s *Subscription) Lagged() bool {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.lagged
}

// Close removes the subscription. Idempotent.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.closeLocked()
}

func (s *Subscription) closeLocked() {
	if s.closed {
		return
	}
	s.closed = true
	close(s.ch)
	delete(s.hub.subs[s.key], s)
	if len(s.hub.subs[s.key]) == 0 {
		delete(s.hub.subs, s.key)
	}
}
