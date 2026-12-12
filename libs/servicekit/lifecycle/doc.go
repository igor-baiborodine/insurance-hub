// Package lifecycle provides transport startup and shutdown mechanics shared by
// gRPC services with an HTTP gateway. Callers own the shutdown order, budgets,
// readiness transitions and service-specific cleanup.
package lifecycle
