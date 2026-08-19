// Package devfs is the development ConfigurationProvider ([A8], [P19]). It
// reads dev/config/<tenant>/config.yaml and serves it through the outbound
// ConfigurationProvider port, standing in for the consuming application's real
// gRPC provider. It exists to make the platform runnable offline; it is never
// linked into a production build.
package devfs

import (
	"context"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

type fileConfig struct {
	TenantID    string            `yaml:"tenant_id"`
	DisplayName string            `yaml:"display_name"`
	Behaviors   map[string]string `yaml:"behaviors"`
	Principals  []struct {
		Subject string   `yaml:"subject"`
		Scopes  []string `yaml:"scopes"`
	} `yaml:"principals"`
}

// Provider serves tenant config from a directory root.
type Provider struct {
	root string
}

// New roots the provider at the dev/config directory.
func New(root string) *Provider { return &Provider{root: root} }

func (p *Provider) load(tenant string) (fileConfig, error) {
	var fc fileConfig
	path := filepath.Join(p.root, tenant, "config.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		return fc, perr.New(perr.NotFound, "TENANT_CONFIG_NOT_FOUND", perr.T("tenant", tenant))
	}
	if err := yaml.Unmarshal(b, &fc); err != nil {
		return fc, perr.New(perr.Invalid, "TENANT_CONFIG_MALFORMED", perr.T("tenant", tenant))
	}
	return fc, nil
}

// Config returns the tenant's non-secret configuration.
func (p *Provider) Config(ctx context.Context, ec *execctx.ExecutionContext) (ports.TenantConfig, error) {
	fc, err := p.load(ec.Tenant().String())
	if err != nil {
		return ports.TenantConfig{}, err
	}
	return ports.TenantConfig{
		TenantID:    fc.TenantID,
		DisplayName: fc.DisplayName,
		Behaviors:   fc.Behaviors,
	}, nil
}

// Grant returns the scopes a consumer asserts for a subject.
func (p *Provider) Grant(ctx context.Context, ec *execctx.ExecutionContext, subject string) (ports.PrincipalGrant, error) {
	fc, err := p.load(ec.Tenant().String())
	if err != nil {
		return ports.PrincipalGrant{}, err
	}
	for _, pr := range fc.Principals {
		if pr.Subject == subject {
			return ports.PrincipalGrant{Subject: subject, Scopes: pr.Scopes}, nil
		}
	}
	return ports.PrincipalGrant{}, perr.New(perr.NotFound, "PRINCIPAL_NOT_FOUND", perr.T("subject", subject))
}
