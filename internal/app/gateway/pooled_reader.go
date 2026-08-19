package gateway

import (
	"sync"

	"github.com/airuntime/platform/internal/domain/model"
)

// pooledReader binds a bulkhead slot to a stream's lifetime ([14 §3.18]).
//
// A StreamReader holds the provider connection until Close ([15 §3.6]), so the
// concurrency slot must be held for as long as the stream is live. Releasing it
// when CompleteStream returned would mean the bulkhead bounded only stream
// ESTABLISHMENT — leaving the concurrent live streams unbounded, which is
// precisely the case where a slow provider consumes capacity.
//
// It is a pure pass-through in every other respect: it adds no buffering, no
// transformation, and no reordering, so the stream taxonomy the adapter produces
// reaches the caller unchanged.
type pooledReader struct {
	inner model.StreamReader

	// once guarantees the slot is released EXACTLY once. A double release would
	// return a slot the stream never held, permanently inflating the pool's
	// capacity — a bulkhead that silently stops bounding anything is worse than
	// no bulkhead, because it still looks configured.
	once    sync.Once
	release func()
}

// newPooledReader wraps a reader so its bulkhead slot is released when the stream
// ends — whether by exhaustion, error, or explicit Close. A nil release (the
// bulkhead being disabled) yields the inner reader untouched, so a disabled
// policy adds no wrapper to the request path at all.
func newPooledReader(inner model.StreamReader, release func()) model.StreamReader {
	if release == nil {
		return inner
	}
	return &pooledReader{inner: inner, release: release}
}

// Recv passes the chunk through and releases the slot at the stream's natural
// end. Releasing on exhaustion and on error matters: a caller that reads a stream
// to completion has no obligation to Close it, so waiting for Close alone would
// leak a slot on every well-behaved fully-consumed stream — the common case, and
// one that would exhaust the pool under entirely normal traffic.
func (p *pooledReader) Recv() (model.StreamChunk, bool, error) {
	chunk, ok, err := p.inner.Recv()
	if !ok || err != nil {
		p.free()
	}
	return chunk, ok, err
}

// Close releases the slot and closes the underlying stream. Safe to call after
// exhaustion, and safe to call more than once.
func (p *pooledReader) Close() error {
	err := p.inner.Close()
	p.free()
	return err
}

func (p *pooledReader) free() {
	p.once.Do(p.release)
}
