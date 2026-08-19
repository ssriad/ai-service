package ports

import (
	"context"

	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// ResponseCache is the outbound seam for the gateway's EXACT-match response
// cache ([14 §3.11], exact tier). It stores canonical responses only — no
// provider format ever crosses this port ([14 §3.4]).
//
// The key is opaque to the implementation: the gateway composes it (including
// the tenant, [14 I9], [ADR-0000 P14]) and the store treats it as a byte string.
// That placement is deliberate — key composition is a correctness decision the
// architecture assigns to the gateway, so no cache implementation can weaken it
// by choosing its own key. An implementation that partitioned by tenant on its
// own would be duplicating, and could contradict, the composed key.
//
// Get reports found=false for both a miss and an expired entry; an expired entry
// is indistinguishable from an absent one to the caller. Errors are reserved for
// genuine store failures, which the gateway treats as a miss ([14 §3.11]: a
// cache is an optimization, never a source of request failure).
//
// Implementations MUST be safe for concurrent use.
type ResponseCache interface {
	// Get returns the cached completion for key, if one is live.
	Get(ctx context.Context, ec *execctx.ExecutionContext, key string) (model.CompleteResponse, bool, error)
	// Put stores resp under key. A store that is full evicts by its own bounded
	// policy; Put never blocks on capacity.
	Put(ctx context.Context, ec *execctx.ExecutionContext, key string, resp model.CompleteResponse) error
}
