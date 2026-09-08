package e2e

import (
	"time"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	"github.com/airuntime/platform/internal/adapter/grpcapi"
	"github.com/airuntime/platform/internal/platform/obs"
)

// testInterceptors builds the full interceptor stack ([20 §10]) the way the
// composition root does, so e2e drives the real chain — recovery, tracing,
// metrics, logging, claims extraction, deadline, and validation — not just auth.
func testInterceptors() *grpcapi.Interceptors {
	return grpcapi.NewInterceptors(obs.NewNoop(), 30*time.Second, map[string]bool{
		airuntimev1.ConversationService_CreateConversation_FullMethodName: true,
		airuntimev1.RunService_ResolveApproval_FullMethodName:             true,
	}, grpcapi.AuthConfig{})
}
