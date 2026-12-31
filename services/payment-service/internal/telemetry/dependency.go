package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyPostgreSQL            = "postgresql"
	DependencyObjectStore           = "object_store"
	ReadinessGateway                = "gateway"
	ReadinessRegistration           = "registration"
	ReadinessStatement              = "statement"
	OperationListAccounts           = "list_accounts"
	OperationReadAccountBalance     = "read_account_balance"
	OperationStoreRegistration      = "store_registration"
	OperationStoreStatement         = "store_statement"
	OperationResumeStatement        = "resume_statement"
	OperationListPostedStatements   = "list_posted_statements"
	OperationArchiveStatement       = "archive_statement"
	OperationListStatements         = "list_statements"
	OperationReadStatement          = "read_statement"
	OperationReadProcessedStatement = "read_processed_statement"
)

// dependencySettings declares Payment's bounded dependency, operation and readiness values.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.payment",
	Calls: map[string][]string{
		DependencyPostgreSQL: {
			OperationListAccounts,
			OperationReadAccountBalance,
			OperationStoreRegistration,
			OperationStoreStatement,
			OperationResumeStatement,
			OperationListPostedStatements,
			OperationArchiveStatement,
		},
		DependencyObjectStore: {
			OperationListStatements,
			OperationReadStatement,
			OperationReadProcessedStatement,
			OperationArchiveStatement,
		},
	},
	Readiness: []string{
		ReadinessGateway, DependencyPostgreSQL, DependencyObjectStore,
		ReadinessRegistration, ReadinessStatement,
	},
}

// NewDependencyObserver constructs the Payment dependency signal owner. It records the latest
// readiness result of each required dependency and the bounded outcome of each PostgreSQL and
// object-store call.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
) (*kittelemetry.DependencyObserver, error) {
	return kittelemetry.NewDependencyObserver(
		logger, meterProvider, tracerProvider, dependencySettings,
	)
}
