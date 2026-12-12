package lifecycle

import (
	"context"
	"net/http"
	"sync"
)

// HandlerTracker serves requests through the next handler until drain starts
// and counts those in flight. Requests arriving after BeginDrain are served by
// the unavailable handler and are not counted.
type HandlerTracker struct {
	next        http.Handler
	unavailable http.Handler
	mu          sync.Mutex
	draining    bool
	active      sync.WaitGroup
}

// NewHandlerTracker returns a tracker over nonnil next and unavailable handlers.
func NewHandlerTracker(next, unavailable http.Handler) *HandlerTracker {
	return &HandlerTracker{next: next, unavailable: unavailable}
}

// ServeHTTP routes the request by drain state.
func (tracker *HandlerTracker) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	tracker.mu.Lock()
	if tracker.draining {
		tracker.mu.Unlock()
		tracker.unavailable.ServeHTTP(writer, request)
		return
	}
	tracker.active.Add(1)
	tracker.mu.Unlock()
	defer tracker.active.Done()
	tracker.next.ServeHTTP(writer, request)
}

// BeginDrain sends every later request to the unavailable handler.
func (tracker *HandlerTracker) BeginDrain() {
	tracker.mu.Lock()
	tracker.draining = true
	tracker.mu.Unlock()
}

// Wait reports whether the in-flight requests finished before ctx was done.
// Call it after BeginDrain, so that no new request is counted while it waits.
func (tracker *HandlerTracker) Wait(ctx context.Context) bool {
	done := make(chan struct{})
	go func() { tracker.active.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}
