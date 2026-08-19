// Package run is the application service for reading run state (L2, [03 §3.1]).
// It serves GetRun ([20 §3], [16 §3.11]): a read-only, tenant-scoped snapshot of
// a run DERIVED from the authoritative Execution Graph ([ADR-0021], [06 §3.7]),
// never a separately persisted record. No transport types, no SQL, no vendor
// SDKs cross this boundary.
//
// Every method's second parameter is *execctx.ExecutionContext ([ADR-0000 P18],
// enforced by the execctxsig analyzer).
package run

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/execution"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ScopeReadRun is the authorization scope required to read a run's state
// ([18 §3.4]). Deny by default: an absent scope is a denial ([18 §1]). The
// service checks it; it does not define policy.
const ScopeReadRun = "run.read"

// Service serves run reads over the GraphReader port. It holds no run state of
// its own — the Execution Graph is the single source of truth.
type Service struct {
	reader ports.GraphReader
	obs    obs.Facilities
}

// New constructs the service (constructors are exempt from the ec-signature
// rule, [ADR-0012 §6]).
func New(reader ports.GraphReader, o obs.Facilities) *Service {
	return &Service{reader: reader, obs: o}
}

// Snapshot returns the current, derived state of a run. It reads the run's
// committed nodes (graph_seq order) and folds them with the pure, run-scoped
// execution.RunSnapshot — so two calls over the same graph return an identical
// snapshot and a completed run never regresses ([ADR-0000 P9], [ADR-0021]).
//
// A run with no committed nodes does not exist from the reader's perspective and
// maps to NotFound — the typed error a client receives after a stream resume
// falls past the retained window ([16 §3.11], [20 §15]).
func (s *Service) Snapshot(ctx context.Context, ec *execctx.ExecutionContext, runID string) (execution.Snapshot, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "run.Snapshot")
	defer span.End()

	if !ec.Principal().HasScope(ScopeReadRun) {
		s.obs.Log.Error(ctx, ec, "run.get.denied")
		return execution.Snapshot{}, perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeReadRun))
	}
	if runID == "" {
		return execution.Snapshot{}, perr.New(perr.Invalid, "RUN_ID_REQUIRED")
	}

	nodes, err := s.reader.RunNodes(ctx, ec, runID)
	if err != nil {
		s.obs.Log.Error(ctx, ec, "run.get.read_failed", obs.F("err", perr.AsError(err).Code()))
		return execution.Snapshot{}, err
	}
	if len(nodes) == 0 {
		return execution.Snapshot{}, perr.New(perr.NotFound, "RUN_NOT_FOUND", perr.T("run_id", runID))
	}

	snap := execution.RunSnapshot(nodes)
	span.SetAttr("run_id", runID)
	span.SetAttr("run_phase", string(snap.Phase))
	s.obs.Meter.Count("run_snapshot_total")
	return snap, nil
}
