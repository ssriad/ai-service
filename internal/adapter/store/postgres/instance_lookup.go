package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/app/workflowexec"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// InstanceLookup implements workflowexec.InstanceReader over a
// cross-tenant, BYPASSRLS pool (airuntime_relay, migration 0013's own
// grant) — deliberately NOT RLS-scoped, unlike WorkflowReader.
//
// Why: every workflowexec entry point (ExecuteTask, AdvanceInstance,
// ResumeApproval/Event/Timer) is handed only an instance id — from a
// JetStream task payload, a resume call, or a timer poll — with NO
// tenant claim yet; discovering the tenant IS this lookup's job. An
// RLS-scoped read bound to a tenant-less ExecutionContext would see
// app_current_tenant() = '' and correctly, silently return zero rows,
// which is fail-closed behaving exactly as designed but makes the
// lookup structurally impossible to satisfy — not a bug in RLS, a
// mismatch between "this read needs a tenant to run" and "this is the
// read that PRODUCES the tenant." WorkflowTaskReader (migration 0011)
// already solves the identical shape of problem for workflow_tasks;
// this is the same reasoning applied to workflow_instances.
type InstanceLookup struct {
	pool *pgxpool.Pool
}

// NewInstanceLookup wraps a relay-role (airuntime_relay) pool.
func NewInstanceLookup(pool *pgxpool.Pool) *InstanceLookup {
	return &InstanceLookup{pool: pool}
}

// Instance reads a workflow instance's own durable metadata
// (workflow_instances, [A5 §4.5]) — tenant, originating run, and pinned
// definition — across every tenant. ec is accepted only to satisfy
// workflowexec.InstanceReader's shared shape ([25 §8]); it is NOT used to
// scope this read, by design.
func (r *InstanceLookup) Instance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) (workflowexec.InstanceInfo, error) {
	var tenantID string
	var originatingRunID, definitionID *string
	err := r.pool.QueryRow(ctx,
		`SELECT tenant_id, originating_run_id, definition_id FROM workflow_instances WHERE id = $1`, instanceID).
		Scan(&tenantID, &originatingRunID, &definitionID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return workflowexec.InstanceInfo{}, perr.New(perr.NotFound, "WORKFLOW_INSTANCE_NOT_FOUND")
		}
		return workflowexec.InstanceInfo{}, perr.New(perr.Unavailable, "WORKFLOW_INSTANCE_READ_FAILED")
	}
	if originatingRunID == nil {
		return workflowexec.InstanceInfo{}, perr.New(perr.DataLoss, "WORKFLOW_INSTANCE_ORIGINATING_RUN_NOT_RECORDED")
	}
	if definitionID == nil {
		return workflowexec.InstanceInfo{}, perr.New(perr.DataLoss, "WORKFLOW_INSTANCE_DEFINITION_NOT_RECORDED")
	}
	return workflowexec.InstanceInfo{
		TenantID: tenantID, OriginatingRunID: *originatingRunID, DefinitionID: *definitionID,
	}, nil
}

var _ workflowexec.InstanceReader = (*InstanceLookup)(nil)
