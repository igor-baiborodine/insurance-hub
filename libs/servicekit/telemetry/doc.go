// Package telemetry owns explicit OpenTelemetry provider lifecycle, propagation configuration,
// safe export diagnostics, Go runtime instruments, the database pool and dependency observers,
// and the shared scopes, outcomes and histogram views. Callers retain ownership of their declared
// dependency sets, other business instruments, transport instrumentation and process-global
// diagnostics installation.
package telemetry
