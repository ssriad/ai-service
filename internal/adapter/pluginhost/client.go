package pluginhost

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Client is one plugin instance's gRPC connection ([05 §3.7.1] "each plugin
// version is its own deployment and its own process"), implementing
// ports.PluginInstancePort. Constructed from an already-established
// *grpc.ClientConn — mTLS, credentials, and dial options are the
// COMPOSITION ROOT's concern ([03 §3.1.5]), exactly as the M3 gateway left
// TLS material to httptransport.Config rather than this package inventing a
// certificate model.
type Client struct {
	wire airuntimepluginv1.PluginServiceClient
	// requestTimeout bounds EVERY call this client makes when the caller's
	// own context carries no deadline — [ADR-0000 P6] everything bounded, the
	// same discipline the M3 HTTP transport applied ("RequestTimeout... a
	// hard cap NEVER extends" — withDeadline there is this package's
	// boundTimeout below).
	requestTimeout time.Duration
}

// Config is Client's construction input.
type Config struct {
	// RequestTimeout bounds a call when the caller's context has no
	// deadline. Required — a zero value would mean unbounded calls to a
	// process the runtime does not control.
	RequestTimeout time.Duration
}

// New constructs a Client over an already-dialed connection.
func New(cfg Config, wire airuntimepluginv1.PluginServiceClient) (*Client, error) {
	if cfg.RequestTimeout <= 0 {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_REQUEST_TIMEOUT_REQUIRED")
	}
	if wire == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_CLIENT_REQUIRED")
	}
	return &Client{wire: wire, requestTimeout: cfg.RequestTimeout}, nil
}

var _ ports.PluginInstancePort = (*Client)(nil)

// boundTimeout returns a context bounded by the SOONER of the caller's own
// deadline and this client's configured hard cap — never extending a
// caller's deadline, mirroring the M3 gateway HTTP transport's identical
// rule ([15 §3.11] increment 5 "withDeadline... NEVER extends").
// context.WithTimeout already takes the sooner of an existing deadline and
// the new one, so a single call covers both the deadline-present and
// deadline-absent cases.
func (c *Client) boundTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.requestTimeout)
}

// Handshake implements ports.PluginInstancePort.
func (c *Client) Handshake(ctx context.Context, ec *execctx.ExecutionContext, hostABI int) (ports.PluginManifest, error) {
	ctx, cancel := c.boundTimeout(ctx)
	defer cancel()

	resp, err := c.wire.Handshake(ctx, &airuntimepluginv1.HandshakeRequest{HostAbiVersion: int32(hostABI)})
	if err != nil {
		return ports.PluginManifest{}, classifyTransportError(err)
	}
	return manifestFromWire(resp)
}

// Health implements ports.PluginInstancePort.
func (c *Client) Health(ctx context.Context, ec *execctx.ExecutionContext) (ports.PluginHealth, error) {
	ctx, cancel := c.boundTimeout(ctx)
	defer cancel()

	resp, err := c.wire.Health(ctx, &airuntimepluginv1.HealthRequest{})
	if err != nil {
		// A transport failure IS a health signal, not a caller-visible error
		// ([05 §3.4] "A plugin that stops responding is treated as
		// unhealthy, not as an error to propagate") — the port's own
		// PluginHealth type has no error return alongside a false result for
		// exactly this reason: an unreachable instance and a
		// reachable-but-unhealthy instance are the SAME signal to the
		// lifecycle state machine.
		return ports.PluginHealth{Live: false, Ready: false, Detail: "unreachable"}, nil
	}
	return healthFromWire(resp), nil
}

// Invoke implements ports.PluginInstancePort.
func (c *Client) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req ports.PluginInvocation) ([]byte, error) {
	ctx, cancel := c.boundTimeout(ctx)
	defer cancel()

	resp, err := c.wire.Invoke(ctx, &airuntimepluginv1.InvokeRequest{
		CapabilityId:      string(req.CapabilityID),
		CapabilityVersion: req.CapabilityVersion,
		Arguments:         req.Arguments,
		Context:           narrowedContextToWire(req.Context),
	})
	if err != nil {
		return nil, classifyTransportError(err)
	}
	return resp.GetResult(), nil
}

// classifyTransportError maps a gRPC transport failure into the platform
// error taxonomy ([A7]) — never a bare fmt.Errorf-wrapped gRPC status,
// which would leak transport detail across the boundary this package
// exists to hold ([03 §9.1]).
//
// A plugin's gRPC error carries only a bare codes.Code, never a structured
// airuntimev1.ErrorDetail: that type lives in the airuntime.v1 package,
// which airuntime.plugin.v1 must not import (the same public-package
// classification boundary [21 §6.2] governs — plugin.v1 and v1 are siblings,
// not one importing the other). So this mapping is coarser than the
// server-side grpcapi.grpcCode/grpcClass tables it otherwise mirrors: class
// only, no code, no attributes — a plugin cannot hand the runtime a typed
// business error, only a transport-level outcome.
func classifyTransportError(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return perr.New(perr.Unavailable, "PLUGINHOST_TRANSPORT_ERROR")
	}
	return perr.New(classFromCode(st.Code()), "PLUGINHOST_CALL_FAILED")
}

// classFromCode is the client-side inverse of grpcapi.grpcCode — mapping a
// gRPC status code BACK to a platform error class, total over the codes a
// plugin call can plausibly return.
func classFromCode(c codes.Code) perr.Class {
	switch c {
	case codes.InvalidArgument:
		return perr.Invalid
	case codes.NotFound:
		return perr.NotFound
	case codes.Aborted:
		return perr.Conflict
	case codes.FailedPrecondition:
		return perr.FailedPrecondition
	case codes.Unauthenticated:
		return perr.Unauthenticated
	case codes.PermissionDenied:
		return perr.Denied
	case codes.ResourceExhausted:
		return perr.ResourceExhausted
	case codes.DeadlineExceeded:
		return perr.DeadlineExceeded
	case codes.Canceled:
		return perr.Cancelled
	case codes.Unavailable:
		return perr.Unavailable
	case codes.Unimplemented:
		return perr.Unimplemented
	default:
		return perr.Internal
	}
}
