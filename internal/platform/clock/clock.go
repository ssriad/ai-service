// Package clock is the sanctioned time source ([25 §9]). Decision-path code
// reads time through a Clock so replay is deterministic ([ADR-0000 P9]); the
// determinism analyzer permits time.Now only here.
package clock

import "time"

// Clock supplies the current time. Injected, never read ambiently.
type Clock interface {
	Now() time.Time
}

// System is the production clock.
type System struct{}

func (System) Now() time.Time { return time.Now() }

// Fixed is a test clock returning a frozen time.
type Fixed struct{ T time.Time }

func (f Fixed) Now() time.Time { return f.T }
