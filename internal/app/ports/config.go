package ports

import (
	"context"

	"github.com/airuntime/platform/internal/platform/execctx"
)

// TenantConfig is the resolved, non-secret configuration a consuming
// application supplies for a tenant ([P19]). The runtime owns none of it; it
// requests it through ConfigurationProvider at the request boundary. Secrets
// are never returned here — only references the platform resolves separately
// ([18 §3.9]).
type TenantConfig struct {
	TenantID    string
	DisplayName string
	// Behaviors is opaque key/value guidance the Behavior framework interprets
	// ([27]); the provider does not give it meaning.
	Behaviors map[string]string
}

// PrincipalGrant is the scope set a consumer asserts for a subject ([18 §3.4]).
type PrincipalGrant struct {
	Subject string
	Scopes  []string
}

// ConfigurationProvider is the outbound port the runtime calls to obtain tenant
// configuration and principal grants. In production the consuming application
// implements it over gRPC; in development the filesystem-backed fake stands in.
type ConfigurationProvider interface {
	Config(ctx context.Context, ec *execctx.ExecutionContext) (TenantConfig, error)
	Grant(ctx context.Context, ec *execctx.ExecutionContext, subject string) (PrincipalGrant, error)
}
