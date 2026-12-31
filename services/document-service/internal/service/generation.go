package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/jsreport"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/objectstore"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/postgres"
)

type generationRuntime interface {
	Execute(context.Context, domain.PolicyRegistration) (application.GenerationResult, error)
	Check(context.Context) error
	Close()
}

type productionGeneration struct {
	useCase      *application.GenerateDocument
	renderer     *jsreport.Client
	uploader     *objectstore.Writer
	pool         *pgxpool.Pool
	poolObserver *kittelemetry.PoolObserver
}

func newProductionGeneration(
	ctx context.Context,
	settings config.Events,
	maximumDocumentBytes int,
	observer *kittelemetry.DependencyObserver,
	lookup application.DocumentMetadataLookup,
	meterProvider metric.MeterProvider,
) (generationRuntime, error) {
	if observer == nil || lookup == nil || meterProvider == nil {
		return nil, errors.New(
			"initialize document generation: dependency observer, lookup and meter provider " +
				"are required",
		)
	}
	pool, err := postgres.OpenPool(ctx, settings.WriterDatabase)
	if err != nil {
		return nil, errors.New("initialize document generation: open writer database")
	}
	closePool := true
	defer func() {
		if closePool {
			pool.Close()
		}
	}()
	poolObserver, err := postgres.NewPoolObserver(pool, meterProvider, postgres.WriterPoolName)
	if err != nil {
		return nil, errors.New("initialize document generation: observe writer pool")
	}
	closePoolObserver := true
	defer func() {
		if closePoolObserver {
			_ = poolObserver.Close()
		}
	}()
	metadata, err := postgres.NewWriter(
		pool,
		poolObserver,
		settings.WriterDatabase.AcquireTimeout,
		settings.WriterDatabase.QueryTimeout,
	)
	if err != nil {
		return nil, errors.New("initialize document generation: configure metadata writer")
	}
	renderer, err := jsreport.NewClient(jsreport.Settings{
		Origin: settings.JSReportOrigin, ConnectTimeout: settings.RendererConnectTimeout,
		RequestTimeout: settings.RendererRequestTimeout, MaximumBytes: maximumDocumentBytes,
	})
	if err != nil {
		return nil, errors.New("initialize document generation: configure renderer")
	}
	uploader, err := objectstore.NewWriter(
		settings.WriterObjectStore,
		settings.UploadTimeout,
		maximumDocumentBytes,
	)
	if err != nil {
		renderer.Close()
		return nil, errors.New("initialize document generation: configure object writer")
	}
	useCase, err := application.NewGenerateDocument(
		newObservedPolicyRenderer(renderer, observer),
		newObservedDocumentUploader(uploader, observer),
		newObservedDocumentMetadataWriter(metadata, observer),
		newObservedDocumentMetadataLookup(lookup, observer),
	)
	if err != nil {
		uploader.Close()
		renderer.Close()
		return nil, errors.New("initialize document generation: configure use case")
	}
	closePool, closePoolObserver = false, false
	return &productionGeneration{
		useCase: useCase, renderer: renderer, uploader: uploader, pool: pool,
		poolObserver: poolObserver,
	}, nil
}

func (generation *productionGeneration) Execute(
	ctx context.Context,
	registration domain.PolicyRegistration,
) (application.GenerationResult, error) {
	return generation.useCase.Execute(ctx, registration)
}

func (generation *productionGeneration) Check(ctx context.Context) error {
	if err := generation.pool.Ping(ctx); err != nil {
		return errors.New("check document generation: writer database unavailable")
	}
	return nil
}

func (generation *productionGeneration) Close() {
	if generation == nil {
		return
	}
	generation.uploader.Close()
	generation.renderer.Close()
	_ = generation.poolObserver.Close()
	generation.pool.Close()
}

var _ generationRuntime = (*productionGeneration)(nil)
