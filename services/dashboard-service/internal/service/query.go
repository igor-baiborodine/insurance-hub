package service

import (
	"context"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/dashboard-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/dashboard-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/dashboard-service/internal/telemetry"
)

// CallObserver starts one observed dependency call; the returned function records its outcome.
type CallObserver interface {
	Start(
		ctx context.Context,
		dependency string,
		operation string,
	) (context.Context, func(context.Context, string))
}

type observedTotalSalesReader struct {
	reader   application.TotalSalesReader
	observer CallObserver
}

func newObservedTotalSalesReader(
	reader application.TotalSalesReader,
	observer CallObserver,
) application.TotalSalesReader {
	return &observedTotalSalesReader{reader: reader, observer: observer}
}

func (reader *observedTotalSalesReader) ReadTotalSales(
	ctx context.Context,
	query application.TotalSalesQuery,
) ([]domain.ProductSales, error) {
	dependencyCtx, finish := reader.observer.Start(
		ctx,
		telemetry.DependencyElasticsearch,
		telemetry.OperationTotalSales,
	)
	result, err := reader.reader.ReadTotalSales(dependencyCtx, query)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return result, err
}

type observedAgentSalesReader struct {
	reader   application.AgentSalesReader
	observer CallObserver
}

func newObservedAgentSalesReader(
	reader application.AgentSalesReader,
	observer CallObserver,
) application.AgentSalesReader {
	return &observedAgentSalesReader{reader: reader, observer: observer}
}

func (reader *observedAgentSalesReader) ReadAgentSales(
	ctx context.Context,
	query application.AgentSalesQuery,
) ([]domain.AgentSales, error) {
	dependencyCtx, finish := reader.observer.Start(
		ctx,
		telemetry.DependencyElasticsearch,
		telemetry.OperationAgentSales,
	)
	result, err := reader.reader.ReadAgentSales(dependencyCtx, query)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return result, err
}

type observedSalesTrendsReader struct {
	reader   application.SalesTrendsReader
	observer CallObserver
}

func newObservedSalesTrendsReader(
	reader application.SalesTrendsReader,
	observer CallObserver,
) application.SalesTrendsReader {
	return &observedSalesTrendsReader{reader: reader, observer: observer}
}

func (reader *observedSalesTrendsReader) ReadSalesTrends(
	ctx context.Context,
	query application.SalesTrendsQuery,
) ([]domain.PeriodSales, error) {
	dependencyCtx, finish := reader.observer.Start(
		ctx,
		telemetry.DependencyElasticsearch,
		telemetry.OperationSalesTrends,
	)
	result, err := reader.reader.ReadSalesTrends(dependencyCtx, query)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return result, err
}
