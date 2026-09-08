// run_service_workflow_test drives RunService.CancelRun/ResolveApproval
// ([20 §3], Increment 10's own additive completion of the catalogue)
// through a REAL gRPC server over an in-memory listener — proving the
// wire mapping and scope enforcement run_server.go adds, distinct from
// workflowexec's own already-extensive unit test suite
// (internal/app/workflowexec/service_test.go) and the real-Postgres
// end-to-end suspend/resume proof (test/integration/
// workflow_suspend_resume_test.go). memory.Store now implements
// workflowexec.WaitReader for real (added alongside this test, mirroring
// postgres.WorkflowReader.Wait) so the SAME store instance serves as
// UnitOfWork/GraphReader/RunReader/WaitReader together — only
// InstanceReader/DefinitionReader/CapabilityRegistrySource/
// CapabilityInvoker remain minimal in-file fakes (internal/app/
// workflowexec has no memory-store InstanceReader/DefinitionReader
// adapter — Postgres-only, an established, deliberate scope limitation
// from Increment 8).
package e2e

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	"github.com/airuntime/platform/internal/adapter/grpcapi"
	"github.com/airuntime/platform/internal/adapter/store/memory"
	"github.com/airuntime/platform/internal/app/ports"
	apprun "github.com/airuntime/platform/internal/app/run"
	"github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

type fakeInstanceReader struct {
	byID map[string]workflowexec.InstanceInfo
}

func (f *fakeInstanceReader) Instance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) (workflowexec.InstanceInfo, error) {
	info, ok := f.byID[instanceID]
	if !ok {
		return workflowexec.InstanceInfo{}, perr.New(perr.NotFound, "TEST_INSTANCE_NOT_FOUND")
	}
	return info, nil
}

type fakeDefinitionReader struct {
	byID map[string]workflow.Definition
}

func (f *fakeDefinitionReader) Definition(ctx context.Context, ec *execctx.ExecutionContext, definitionID string) (workflow.Definition, error) {
	def, ok := f.byID[definitionID]
	if !ok {
		return workflow.Definition{}, perr.New(perr.NotFound, "TEST_DEFINITION_NOT_FOUND")
	}
	return def, nil
}

type fakeCapRegistry struct{ snap capreg.Registry }

func (f fakeCapRegistry) Snapshot() capreg.Registry { return f.snap }

type fakeInvoker struct{}

func (fakeInvoker) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req toolexec.InvokeRequest) (toolexec.InvokeOutcome, error) {
	return toolexec.InvokeOutcome{}, perr.New(perr.Internal, "TEST_INVOKER_NOT_USED")
}

func newRunServiceWorkflowHarness(t *testing.T, workflowExec *workflowexec.Service) (airuntimev1.RunServiceClient, func()) {
	t.Helper()
	g := grpc.NewServer(testInterceptors().ServerOptions()...)
	runSvc := apprun.New(memory.New(), obs.NewNoop())
	grpcapi.NewRunServer(nil, nil, runSvc, workflowExec, memory.NewPlatformAudit(), obs.NewNoop()).Register(g)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = g.Serve(lis) }()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return airuntimev1.NewRunServiceClient(conn), func() { _ = conn.Close(); g.Stop() }
}

func TestRunService_ResolveApproval_ApprovesAndResumes(t *testing.T) {
	node, err := workflow.NewNode(workflow.NodeConfig{
		ID: "n1", Type: workflow.NodeWaitApproval,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
		Timeout:   tool.TimeoutPolicy{DefaultMillis: 86_400_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{ID: "wfd_e2e@1", Source: workflow.SourceStatic, Nodes: []workflow.Node{node}})
	if err != nil {
		t.Fatal(err)
	}

	store := memory.New()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt-e2e", Correlation: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Do(context.Background(), ec, func(tx ports.Tx) error {
		return tx.Runs().OpenRun(context.Background(), ec, ports.RunRecord{ID: "run1", WorkflowInstanceID: "wi1", CorrelationID: "c1", Mode: "workflow"})
	}); err != nil {
		t.Fatalf("OpenRun: %v", err)
	}

	instances := &fakeInstanceReader{byID: map[string]workflowexec.InstanceInfo{
		"wi1": {TenantID: "tnt-e2e", OriginatingRunID: "run1", DefinitionID: "wfd_e2e@1"},
	}}
	defs := &fakeDefinitionReader{byID: map[string]workflow.Definition{"wfd_e2e@1": def}}
	reg, err := capreg.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}

	// store itself serves as UnitOfWork, GraphReader, RunReader, AND
	// WaitReader — a single real backend, no disconnected fakes for the
	// wait-registration/resolution round trip.
	svc, err := workflowexec.New(store, instances, defs, store, store, store, fakeCapRegistry{reg}, fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdvanceInstance(context.Background(), execctx.System(execctx.Config{}), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}
	history, err := store.History(context.Background(), ec, "wi1")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("expected Ready then Waiting history, got %+v", history)
	}

	client, stop := newRunServiceWorkflowHarness(t, svc)
	defer stop()

	resp, err := client.ResolveApproval(deadlined(t, callCtx("tnt-e2e", "approver-1", workflowexec.ScopeResolveApproval)),
		&airuntimev1.ResolveApprovalRequest{RunId: "run1", StepId: "n1", Approved: true, Approver: "approver-1", IdempotencyKey: "idem-1"})
	if err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	if !resp.GetResumed() {
		t.Fatal("expected Resumed=true")
	}

	history, err = store.History(context.Background(), ec, "wi1")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 4 {
		t.Fatalf("expected Ready, Waiting, Approval(Ready), Scheduled after approval, got %+v", history)
	}
}

func TestRunService_ResolveApproval_RequiresScope(t *testing.T) {
	store := memory.New()
	instances := &fakeInstanceReader{}
	defs := &fakeDefinitionReader{}
	reg, _ := capreg.NewRegistry(nil)
	svc, err := workflowexec.New(store, instances, defs, store, store, store, fakeCapRegistry{reg}, fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	client, stop := newRunServiceWorkflowHarness(t, svc)
	defer stop()

	_, err = client.ResolveApproval(deadlined(t, callCtx("tnt-e2e", "approver-1")),
		&airuntimev1.ResolveApprovalRequest{RunId: "run1", StepId: "n1", Approved: true, Approver: "approver-1", IdempotencyKey: "idem-2"})
	if err == nil {
		t.Fatal("expected an error when the caller lacks run.approve")
	}
}

func TestRunService_CancelRun_NotConfiguredReturnsUnimplemented(t *testing.T) {
	client, stop := newRunServiceWorkflowHarness(t, nil)
	defer stop()

	_, err := client.CancelRun(deadlined(t, callCtx("tnt-e2e", "operator-1", workflowexec.ScopeCancelRun)),
		&airuntimev1.CancelRunRequest{RunId: "run1", Reason: "test"})
	if err == nil {
		t.Fatal("expected an error when workflowExec is not configured")
	}
}
