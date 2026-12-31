package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyPostgreSQL    = "postgresql"
	DependencyObjectStore   = "object_store"
	DependencyJSReport      = "jsreport"
	OperationFindObjectKey  = "find_object_key"
	OperationInsertDocument = "insert_document"
	OperationReadDocument   = "read_document"
	OperationUploadDocument = "upload_document"
	OperationRenderPolicy   = "render_policy"
	ReadinessGateway        = "gateway"
	ReadinessRegistration   = "registration"
)

// dependencySettings declares Document's bounded dependency, operation and readiness values.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.document",
	Calls: map[string][]string{
		DependencyPostgreSQL: {
			OperationFindDocuments, OperationFindObjectKey, OperationInsertDocument,
		},
		DependencyObjectStore: {OperationReadDocument, OperationUploadDocument},
		DependencyJSReport:    {OperationRenderPolicy},
	},
	Readiness: []string{
		ReadinessGateway,
		DependencyPostgreSQL,
		DependencyObjectStore,
		ReadinessRegistration,
	},
}

// NewDependencyObserver constructs the Document dependency signal owner. It records each
// dependency call's outcome and duration, and the latest readiness result of each required
// dependency so an operator can tell which boundary withdrew readiness.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
) (*kittelemetry.DependencyObserver, error) {
	return kittelemetry.NewDependencyObserver(
		logger, meterProvider, tracerProvider, dependencySettings,
	)
}
