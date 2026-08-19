// Package execution is the application service for the Execution Graph (L2).
// It exposes replay as a first-class operation: reconstruct a durable
// timeline's runtime state from its authoritative, append-only history, with
// no side effects ([ADR-0021], [07 §3.8.3]).
//
// Replay reads through the GraphReader port and folds via the pure domain
// reducer. It writes nothing and enqueues nothing — reconstructing state must
// never re-emit the side effects already recorded, which is the guarantee that
// makes crash recovery safe.
package execution

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	domain "github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// Service replays Execution Graphs.
type Service struct {
	reader ports.GraphReader
	obs    obs.Facilities
}

// New constructs the service.
func New(reader ports.GraphReader, o obs.Facilities) *Service {
	return &Service{reader: reader, obs: o}
}

// Replay reconstructs the runtime state of a durable timeline from its persisted
// replay-relevant history. Deterministic and side-effect-free: two replays of
// the same instance yield identical state, and neither produces new events.
func (s *Service) Replay(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) (domain.RunState, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "execution.Replay")
	defer span.End()

	nodes, err := s.reader.History(ctx, ec, instanceID)
	if err != nil {
		return domain.RunState{}, err
	}
	state, err := domain.Replay(nodes)
	if err != nil {
		s.obs.Log.Error(ctx, ec, "execution.replay.corrupt", obs.F("instance", instanceID))
		return domain.RunState{}, err
	}
	span.SetAttr("phase", string(state.Phase))
	s.obs.Log.Info(ctx, ec, "execution.replayed",
		obs.F("instance", instanceID),
		obs.F("phase", string(state.Phase)))
	return state, nil
}
