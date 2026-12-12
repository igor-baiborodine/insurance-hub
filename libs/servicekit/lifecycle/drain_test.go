package lifecycle_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/lifecycle"
)

func TestHandlerTracker_UsesUnavailableHandlerAfterDrain(t *testing.T) {
	// given
	nextCalled := false
	tracker := lifecycle.NewHandlerTracker(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { nextCalled = true }),
		http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusServiceUnavailable)
		}),
	)
	tracker.BeginDrain()
	recorder := httptest.NewRecorder()

	// when
	tracker.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))

	// then
	if nextCalled || recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf(
			"drain routing = (next %t, status %d), want unavailable",
			nextCalled,
			recorder.Code,
		)
	}
}

func TestHandlerTracker_WaitsForInFlightRequestUntilDeadline(t *testing.T) {
	// given
	entered := make(chan struct{})
	release := make(chan struct{})
	tracker := lifecycle.NewHandlerTracker(
		http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-release
			writer.WriteHeader(http.StatusOK)
		}),
		http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusServiceUnavailable)
		}),
	)
	inFlight := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		tracker.ServeHTTP(inFlight, httptest.NewRequest(http.MethodGet, "/", nil))
		close(served)
	}()
	<-entered
	tracker.BeginDrain()
	expired, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	// when
	finishedEarly := tracker.Wait(expired)

	// then
	if finishedEarly {
		t.Fatal("Wait() = true while a request was in flight, want false at the deadline")
	}
	close(release)
	<-served
	bounded, cancelBounded := context.WithTimeout(context.Background(), time.Second)
	defer cancelBounded()
	if !tracker.Wait(bounded) || inFlight.Code != http.StatusOK {
		t.Errorf("in-flight request did not complete through the next handler: status %d",
			inFlight.Code)
	}
}
