package httpapi

import (
	"context"
	"net/http"

	"device-telemetry-router/internal/auth"
	"device-telemetry-router/internal/service"
)

// operatorContext injects the authenticated operator (if any) from the
// request into the service context so write operations are attributable.
func operatorContext(r *http.Request) context.Context {
	parent := r.Context()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	operator, ok := auth.OperatorFromContext(ctx)
	if !ok {
		return ctx
	}
	return service.WithOperator(ctx, operator)
}
