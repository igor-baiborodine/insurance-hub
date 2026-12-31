package service

import (
	"context"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/objectstore"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/telemetry"
)

// CallObserver starts one observed dependency call; the returned function records its outcome.
type CallObserver interface {
	Start(
		ctx context.Context,
		dependency string,
		operation string,
	) (context.Context, func(context.Context, string))
}

type observedMetadataReader struct {
	reader   application.MetadataReader
	observer CallObserver
}

func newObservedMetadataReader(
	reader application.MetadataReader,
	observer CallObserver,
) application.MetadataReader {
	return &observedMetadataReader{reader: reader, observer: observer}
}

func (reader *observedMetadataReader) FindByPolicyNumber(
	ctx context.Context,
	policyNumber string,
) ([]domain.StoredDocument, error) {
	dependencyCtx, finish := reader.observer.Start(
		ctx,
		telemetry.DependencyPostgreSQL,
		telemetry.OperationFindDocuments,
	)
	result, err := reader.reader.FindByPolicyNumber(dependencyCtx, policyNumber)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return result, err
}

type observedContentReader struct {
	reader   application.ContentReader
	observer CallObserver
}

func newObservedContentReader(
	reader application.ContentReader,
	observer CallObserver,
) application.ContentReader {
	return &observedContentReader{reader: reader, observer: observer}
}

func (reader *observedContentReader) Read(
	ctx context.Context,
	stored []byte,
) ([]byte, bool, error) {
	if !objectstore.IsObjectKey(stored) {
		return reader.reader.Read(ctx, stored)
	}
	dependencyCtx, finish := reader.observer.Start(
		ctx,
		telemetry.DependencyObjectStore,
		telemetry.OperationReadDocument,
	)
	content, present, err := reader.reader.Read(dependencyCtx, stored)
	outcome := kittelemetry.ErrorOutcome(err)
	if !present && err == nil {
		// A referenced object that is missing is a failed read.
		outcome = kittelemetry.OutcomeError
	}
	finish(dependencyCtx, outcome)
	return content, present, err
}

type observedPolicyRenderer struct {
	renderer application.PolicyRenderer
	observer CallObserver
}

func newObservedPolicyRenderer(
	renderer application.PolicyRenderer,
	observer CallObserver,
) application.PolicyRenderer {
	return &observedPolicyRenderer{renderer: renderer, observer: observer}
}

func (renderer *observedPolicyRenderer) Render(
	ctx context.Context,
	registration domain.PolicyRegistration,
) ([]byte, error) {
	dependencyCtx, finish := renderer.observer.Start(
		ctx,
		telemetry.DependencyJSReport,
		telemetry.OperationRenderPolicy,
	)
	pdf, err := renderer.renderer.Render(dependencyCtx, registration)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return pdf, err
}

type observedDocumentUploader struct {
	uploader application.DocumentUploader
	observer CallObserver
}

func newObservedDocumentUploader(
	uploader application.DocumentUploader,
	observer CallObserver,
) application.DocumentUploader {
	return &observedDocumentUploader{uploader: uploader, observer: observer}
}

func (uploader *observedDocumentUploader) UploadPDF(
	ctx context.Context,
	objectKey string,
	pdf []byte,
) error {
	dependencyCtx, finish := uploader.observer.Start(
		ctx,
		telemetry.DependencyObjectStore,
		telemetry.OperationUploadDocument,
	)
	err := uploader.uploader.UploadPDF(dependencyCtx, objectKey, pdf)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return err
}

type observedDocumentMetadataWriter struct {
	writer   application.DocumentMetadataWriter
	observer CallObserver
}

type observedDocumentMetadataLookup struct {
	lookup   application.DocumentMetadataLookup
	observer CallObserver
}

func newObservedDocumentMetadataLookup(
	lookup application.DocumentMetadataLookup,
	observer CallObserver,
) application.DocumentMetadataLookup {
	return &observedDocumentMetadataLookup{lookup: lookup, observer: observer}
}

func (lookup *observedDocumentMetadataLookup) HasObjectKey(
	ctx context.Context,
	policyNumber string,
	objectKey string,
) (bool, error) {
	dependencyCtx, finish := lookup.observer.Start(
		ctx,
		telemetry.DependencyPostgreSQL,
		telemetry.OperationFindObjectKey,
	)
	recorded, err := lookup.lookup.HasObjectKey(dependencyCtx, policyNumber, objectKey)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return recorded, err
}

func newObservedDocumentMetadataWriter(
	writer application.DocumentMetadataWriter,
	observer CallObserver,
) application.DocumentMetadataWriter {
	return &observedDocumentMetadataWriter{writer: writer, observer: observer}
}

func (writer *observedDocumentMetadataWriter) InsertObjectKey(
	ctx context.Context,
	policyNumber string,
	objectKey string,
) error {
	dependencyCtx, finish := writer.observer.Start(
		ctx,
		telemetry.DependencyPostgreSQL,
		telemetry.OperationInsertDocument,
	)
	err := writer.writer.InsertObjectKey(dependencyCtx, policyNumber, objectKey)
	finish(dependencyCtx, kittelemetry.ErrorOutcome(err))
	return err
}
