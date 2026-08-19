package liveprovider_test

import (
	"context"
	"errors"
	"net"
	"time"
)

// Transient-transport retry for live verification runs.
//
// This retry lives in the RUNNER and wraps only a pre-flight reachability probe.
// It deliberately does NOT wrap the conformance suite:
//
//   - [15 §3.9.1] requires every adapter to disable SDK-level retry, and the
//     suite VERIFIES that. A runner that retried suite calls would reintroduce
//     exactly the nested retry the directive forbids, and would do it outside
//     the adapter where the conformance check cannot see it.
//   - [14 §3.8.3] permits retry only for a "connection failure before request
//     sent", where there is no effect to duplicate. Once any response has begun,
//     a retry may double-bill a request the provider actually executed.
//   - A retried assertion is not an assertion. If the suite's own calls were
//     retried, an intermittently-failing provider would look conformant.
//
// So the rule is narrow and enforced by construction: retry only failures that
// occur before ANY response is received — DNS resolution, TCP connect, TLS
// handshake — and only for the probe that decides whether the endpoint is
// reachable at all. Everything the suite observes is a single attempt.

// isTransientTransportError reports whether an error occurred before any
// response was received and is worth one more attempt.
//
// It matches on error STRUCTURE, not on message text: a substring match on
// "connection refused" would be locale- and version-dependent, and would
// eventually match something that is not a connection failure at all.
func isTransientTransportError(err error) bool {
	if err == nil {
		return false
	}
	// A context that the CALLER cancelled or expired is not transient — retrying
	// it would ignore a deadline that was deliberately set.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	// DNS failures: the request never left the host.
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	// Connect/handshake failures. net.OpError covers dial, and its Op
	// distinguishes a connection attempt from a read on an established
	// connection — a read failure means bytes may already have been exchanged, so
	// it is NOT eligible.
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return opErr.Op == "dial"
	}
	return false
}

// retryPolicy bounds pre-flight retries. Every field is required to be positive
// by newRetryPolicy, so an unbounded retry loop cannot be configured
// ([ADR-0000 P6]).
type retryPolicy struct {
	// MaxAttempts is the TOTAL attempts, including the first.
	MaxAttempts int
	// Backoff is the fixed delay between attempts. Fixed rather than exponential:
	// this is a handful of attempts against one endpoint at startup, and an
	// exponential schedule here would only add variance to a bounded wait.
	Backoff time.Duration
}

// defaultRetryPolicy is deliberately small. The goal is to ride out a transient
// DNS or connect blip, not to wait out a provider outage — a run against an
// unreachable provider should fail quickly and say so.
func defaultRetryPolicy() retryPolicy {
	return retryPolicy{MaxAttempts: 3, Backoff: 500 * time.Millisecond}
}

// retryTransient runs attempt until it succeeds, returns a non-transient error,
// or exhausts the policy. It returns the final error and the number of RETRIES
// performed (attempts beyond the first), so a run that needed them is
// distinguishable from a clean one in the report.
//
// It honours ctx between attempts: a cancelled or expired context stops the loop
// immediately rather than sleeping through a deadline that has already passed.
func retryTransient(ctx context.Context, p retryPolicy, attempt func() error) (retries int, err error) {
	for i := 0; i < p.MaxAttempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return retries, ctx.Err()
			case <-time.After(p.Backoff):
			}
			retries++
		}
		err = attempt()
		if err == nil {
			return retries, nil
		}
		if !isTransientTransportError(err) {
			// A provider or application-level error is returned as-is, unretried:
			// retrying it would corrupt the conformance semantics.
			return retries, err
		}
	}
	return retries, err
}
