package service

import (
	"context"
	"testing"

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/telemetry"
)

func TestNewProductionGeneration_RequiresDependencyObserverAndLookup(t *testing.T) {
	// when
	missingObserver, observerErr := newProductionGeneration(
		context.Background(), config.Events{}, 1, nil, metadataReaderFunc(nil),
	)
	missingLookup, lookupErr := newProductionGeneration(
		context.Background(), config.Events{}, 1, &telemetry.DependencyObserver{}, nil,
	)

	// then
	if observerErr == nil || missingObserver != nil || lookupErr == nil ||
		missingLookup != nil {
		t.Fatalf(
			"generation = (%v, %v), (%v, %v)",
			missingObserver, observerErr, missingLookup, lookupErr,
		)
	}
}
