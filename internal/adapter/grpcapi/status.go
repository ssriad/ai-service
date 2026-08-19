package grpcapi

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// toStatus projects a platform error onto a gRPC status ([20 §6], [A7 §3.4]).
// The status message is EMPTY ([20 §6], [ADR-0037]); everything travels in the
// single ErrorDetail: enumerated class and code, attributes filtered to public
// and tenant disclosure only, explicit retryable, and correlation ids. ec may
// be nil for failures that occur before the ExecutionContext is built.
func toStatus(ec *execctx.ExecutionContext, err error) error {
	e := perr.AsError(err)

	attrs := map[string]string{}
	for _, a := range e.Attrs(perr.Tenant) { // public + tenant only
		attrs[a.Key] = a.Value
	}

	detail := &airuntimev1.ErrorDetail{
		Class:      grpcClass(e.Class()),
		Code:       e.Code(),
		Attributes: attrs,
		Retryable:  e.Retryable(),
	}
	if ec != nil {
		detail.RunId = ec.RunID()
		detail.TraceId = ec.Correlation()
	}

	// Empty status message per [20 §6]; the detail carries everything.
	st := status.New(grpcCode(e.Class()), "")
	withDetail, derr := st.WithDetails(detail)
	if derr != nil {
		return st.Err()
	}
	return withDetail.Err()
}

// grpcCode maps the error class to a gRPC status code ([A7 §3.6]).
func grpcCode(c perr.Class) codes.Code {
	switch c {
	case perr.Invalid:
		return codes.InvalidArgument
	case perr.NotFound:
		return codes.NotFound
	case perr.Conflict:
		return codes.Aborted
	case perr.FailedPrecondition:
		return codes.FailedPrecondition
	case perr.Unauthenticated:
		return codes.Unauthenticated
	case perr.Denied:
		return codes.PermissionDenied
	case perr.ResourceExhausted, perr.Overloaded:
		return codes.ResourceExhausted
	case perr.DeadlineExceeded:
		return codes.DeadlineExceeded
	case perr.Cancelled:
		return codes.Canceled
	case perr.Unavailable:
		return codes.Unavailable
	case perr.Unimplemented:
		return codes.Unimplemented
	default:
		return codes.Internal
	}
}

// grpcClass maps the platform error class to the wire ErrorClass enum ([A7 §3.2]).
func grpcClass(c perr.Class) airuntimev1.ErrorClass {
	switch c {
	case perr.Invalid:
		return airuntimev1.ErrorClass_ERROR_CLASS_INVALID
	case perr.NotFound:
		return airuntimev1.ErrorClass_ERROR_CLASS_NOT_FOUND
	case perr.Conflict:
		return airuntimev1.ErrorClass_ERROR_CLASS_CONFLICT
	case perr.FailedPrecondition:
		return airuntimev1.ErrorClass_ERROR_CLASS_FAILED_PRECONDITION
	case perr.Unauthenticated:
		return airuntimev1.ErrorClass_ERROR_CLASS_UNAUTHENTICATED
	case perr.Denied:
		return airuntimev1.ErrorClass_ERROR_CLASS_DENIED
	case perr.ResourceExhausted:
		return airuntimev1.ErrorClass_ERROR_CLASS_RESOURCE_EXHAUSTED
	case perr.Overloaded:
		return airuntimev1.ErrorClass_ERROR_CLASS_OVERLOADED
	case perr.DeadlineExceeded:
		return airuntimev1.ErrorClass_ERROR_CLASS_DEADLINE_EXCEEDED
	case perr.Cancelled:
		return airuntimev1.ErrorClass_ERROR_CLASS_CANCELLED
	case perr.Unavailable:
		return airuntimev1.ErrorClass_ERROR_CLASS_UNAVAILABLE
	case perr.Unimplemented:
		return airuntimev1.ErrorClass_ERROR_CLASS_UNIMPLEMENTED
	case perr.UnknownEffect:
		return airuntimev1.ErrorClass_ERROR_CLASS_UNKNOWN_EFFECT
	case perr.DataLoss:
		return airuntimev1.ErrorClass_ERROR_CLASS_DATA_LOSS
	default:
		return airuntimev1.ErrorClass_ERROR_CLASS_INTERNAL
	}
}
