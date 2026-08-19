package recovery

import (
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// errBoom is an injected failure used to simulate a relay crash window.
var errBoom = perr.New(perr.Unavailable, "INJECTED")

func principalWith(scopes ...string) shared.Principal {
	return shared.Principal{Subject: "seed", Scopes: scopes}
}

func tenant(s string) shared.TenantID { return shared.TenantID(s) }
