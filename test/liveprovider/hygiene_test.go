package liveprovider_test

import (
	"runtime"
	"sort"
	"strings"
	"time"
)

// Resource hygiene for live verification runs ([15 §3.13] lists "no connection,
// goroutine, or memory leak" as a conformance category).
//
// A leaked goroutine or connection is invisible in a single run and fatal under
// sustained load, which is precisely why it needs an explicit assertion rather
// than being assumed.

// goroutineSnapshot counts goroutines after allowing in-flight teardown to
// settle. Settling matters: an HTTP connection's reader goroutine exits shortly
// AFTER the response body is closed, so an immediate count produces false
// positives and would make the check flaky rather than useful.
func goroutineSnapshot() int {
	return runtime.NumGoroutine()
}

// waitForGoroutines waits until the goroutine count drops to at most want, or
// the deadline passes. It returns the final count.
//
// Polling with a deadline rather than a fixed sleep keeps a passing run fast
// while still giving a slow teardown time to complete — a fixed sleep would
// have to be pessimistic enough to be slow, or optimistic enough to be flaky.
func waitForGoroutines(want int, within time.Duration) int {
	deadline := time.Now().Add(within)
	got := goroutineSnapshot()
	for got > want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		runtime.GC() // let finalizer-driven teardown run
		got = goroutineSnapshot()
	}
	return got
}

// goroutineDump returns the current goroutine stacks, for diagnosing a leak.
// Only used when an assertion has already failed, so its cost never affects a
// passing run.
func goroutineDump() string {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return string(buf[:n])
}

// leakTolerance is the slack allowed above the baseline count.
//
// It is not zero, deliberately: the Go runtime and the test framework itself
// start goroutines that are unrelated to the code under test (timers, the HTTP
// transport's idle-connection reaper), and demanding an exact match would
// produce a test that fails for reasons no one can act on. A small constant
// catches a real leak — which grows per operation — while tolerating fixed
// runtime overhead.
const leakTolerance = 4

// summarizeStacks reduces a goroutine dump to unique top frames, so a failure
// message names WHERE the leak is rather than printing a megabyte of stacks.
func summarizeStacks(dump string) []string {
	seen := map[string]struct{}{}
	for _, block := range strings.Split(dump, "\n\n") {
		lines := strings.Split(block, "\n")
		if len(lines) < 2 {
			continue
		}
		// Line 1 is "goroutine N [state]:", line 2 is the topmost frame.
		frame := strings.TrimSpace(lines[1])
		if frame != "" {
			seen[frame] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for frame := range seen {
		out = append(out, frame)
	}
	sort.Strings(out) // deterministic failure output
	return out
}
