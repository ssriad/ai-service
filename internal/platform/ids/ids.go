// Package ids provides prefixed, sortable identifiers ([02 §3.6]).
//
// Format: <prefix>_<ULID-like>. The prefix makes an ID self-describing in a
// log, a trace, or an error — worth four bytes many times over during an
// incident. IDs sort lexicographically by creation time, and are strictly
// monotonic per process even within a single millisecond.
package ids

import (
	"crypto/rand"
	"encoding/base32"
	"sync"
	"time"
)

var (
	mu          sync.Mutex
	lastMS      uint64
	lastEntropy [10]byte
)

// enc is Crockford-ish base32 without padding: lowercase, URL-safe, sortable.
var enc = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// New returns a prefixed, time-sortable ID. IDs are strictly increasing per
// process: within the same millisecond the 80-bit entropy is incremented from
// the previous value (true ULID monotonicity), and a backwards clock reuses the
// last timestamp rather than emitting a smaller id ([02 §3.6]). Two ids from one
// process therefore always order by creation.
func New(prefix string) string {
	mu.Lock()
	defer mu.Unlock()

	ms := uint64(time.Now().UnixMilli())
	if ms > lastMS {
		lastMS = ms
		_, _ = rand.Read(lastEntropy[:])
	} else {
		// Same millisecond, or a clock that moved backwards: keep lastMS and
		// increment entropy so the id still strictly increases.
		incr(lastEntropy[:])
	}

	var b [16]byte
	b[0] = byte(lastMS >> 40)
	b[1] = byte(lastMS >> 32)
	b[2] = byte(lastMS >> 24)
	b[3] = byte(lastMS >> 16)
	b[4] = byte(lastMS >> 8)
	b[5] = byte(lastMS)
	copy(b[6:], lastEntropy[:])

	return prefix + "_" + enc.EncodeToString(b[:])
}

// incr adds one to a big-endian byte counter, carrying left.
func incr(b []byte) {
	for i := len(b) - 1; i >= 0; i-- {
		b[i]++
		if b[i] != 0 {
			return
		}
	}
}
