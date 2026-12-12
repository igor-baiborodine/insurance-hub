package lifecycle_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/lifecycle"
)

var (
	_ lifecycle.HTTPServer = (*http.Server)(nil)
	_ lifecycle.GRPCServer = (*grpc.Server)(nil)
)

type fakeHTTPServer struct {
	shutdownErr error
	closeErr    error
	closed      bool
}

func (server *fakeHTTPServer) Shutdown(context.Context) error { return server.shutdownErr }

func (server *fakeHTTPServer) Close() error {
	server.closed = true
	return server.closeErr
}

func TestShutdownHTTP(t *testing.T) {
	// given
	errShutdown := errors.New("shutdown failed")
	errClose := errors.New("close failed")
	for _, test := range []struct {
		name       string
		server     *fakeHTTPServer
		wantErr    string
		wantClosed bool
	}{
		{name: "graceful shutdown", server: &fakeHTTPServer{}},
		{
			name:   "already closed is ignored",
			server: &fakeHTTPServer{shutdownErr: http.ErrServerClosed},
		},
		{
			name:       "failure forces close",
			server:     &fakeHTTPServer{shutdownErr: errShutdown},
			wantErr:    "shutdown business HTTP: shutdown failed",
			wantClosed: true,
		},
		{
			name:       "failed force close is also reported",
			server:     &fakeHTTPServer{shutdownErr: errShutdown, closeErr: errClose},
			wantErr:    "shutdown business HTTP: shutdown failed\nforce close business HTTP: close failed",
			wantClosed: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			err := lifecycle.ShutdownHTTP(
				context.Background(),
				"business HTTP",
				test.server,
			)

			// then
			got := errorText(err)
			if got != test.wantErr || test.server.closed != test.wantClosed {
				t.Errorf("ShutdownHTTP() = (%q, closed %t), want (%q, closed %t)",
					got, test.server.closed, test.wantErr, test.wantClosed)
			}
			if test.server.closeErr != nil && !errors.Is(err, errClose) {
				t.Errorf(
					"ShutdownHTTP() error %v does not wrap the close failure",
					err,
				)
			}
		})
	}
}

func TestShutdownHTTP_IgnoresNilServer(t *testing.T) {
	// when
	err := lifecycle.ShutdownHTTP(context.Background(), "business HTTP", nil)
	// then
	if err != nil {
		t.Fatalf("ShutdownHTTP(nil) = %v, want nil", err)
	}
}

// fakeGRPCServer blocks GracefulStop until Stop runs, as *grpc.Server does
// with an active stream. A stuck Stop blocks until the test ends.
type fakeGRPCServer struct {
	gracefulReturns bool
	stuck           bool
	release         chan struct{}
	stopCalled      chan struct{}
}

func newFakeGRPCServer(t *testing.T, gracefulReturns, stuck bool) *fakeGRPCServer {
	t.Helper()
	server := &fakeGRPCServer{
		gracefulReturns: gracefulReturns,
		stuck:           stuck,
		release:         make(chan struct{}),
		stopCalled:      make(chan struct{}),
	}
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	if stuck {
		go func() { <-ended; close(server.release) }()
	}
	return server
}

func (server *fakeGRPCServer) GracefulStop() {
	if !server.gracefulReturns {
		<-server.release
	}
}

func (server *fakeGRPCServer) Stop() {
	close(server.stopCalled)
	if server.stuck {
		<-server.release
		return
	}
	close(server.release)
}

func (server *fakeGRPCServer) stopped() bool {
	select {
	case <-server.stopCalled:
		return true
	default:
		return false
	}
}

func TestStopGRPC(t *testing.T) {
	for _, test := range []struct {
		name            string
		gracefulReturns bool
		stuck           bool
		wantStop        bool
		wantDeadline    bool
	}{
		{name: "graceful stop completes", gracefulReturns: true},
		{name: "graceful deadline falls back to stop", wantStop: true},
		{
			name:         "overall deadline is reported",
			stuck:        true,
			wantStop:     true,
			wantDeadline: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			server := newFakeGRPCServer(t, test.gracefulReturns, test.stuck)
			overall, cancelOverall := context.WithTimeout(
				context.Background(),
				200*time.Millisecond,
			)
			defer cancelOverall()
			graceful, cancelGraceful := context.WithTimeout(
				overall,
				20*time.Millisecond,
			)
			defer cancelGraceful()

			// when
			err := lifecycle.StopGRPC(graceful, overall, server)

			// then
			if server.stopped() != test.wantStop {
				t.Errorf(
					"Stop called = %t, want %t",
					server.stopped(),
					test.wantStop,
				)
			}
			gotDeadline := errors.Is(err, context.DeadlineExceeded)
			if gotDeadline != test.wantDeadline || (err != nil && !gotDeadline) {
				t.Errorf(
					"StopGRPC() = %v, want deadline error %t",
					err,
					test.wantDeadline,
				)
			}
			if test.wantDeadline &&
				errorText(err) != "stop gRPC server: context deadline exceeded" {
				t.Errorf("StopGRPC() message = %q", errorText(err))
			}
		})
	}
}

func TestStopGRPC_IgnoresNilServer(t *testing.T) {
	// when
	err := lifecycle.StopGRPC(context.Background(), context.Background(), nil)
	// then
	if err != nil {
		t.Fatalf("StopGRPC(nil) = %v, want nil", err)
	}
}

func TestUnexpectedServeError(t *testing.T) {
	// given
	cause := errors.New("accept failed")

	// when
	stopped := lifecycle.UnexpectedServeError("gRPC", nil)
	failed := lifecycle.UnexpectedServeError("gRPC", cause)

	// then
	if errorText(stopped) != "serve gRPC: stopped unexpectedly" {
		t.Errorf("UnexpectedServeError(nil) = %q", errorText(stopped))
	}
	if !errors.Is(failed, cause) || errorText(failed) != "serve gRPC: accept failed" {
		t.Errorf("UnexpectedServeError(cause) = %v", failed)
	}
}

type fakeListener struct {
	net.Listener
	closeErr error
}

func (listener fakeListener) Close() error { return listener.closeErr }

func TestCloseListener(t *testing.T) {
	// given
	cause := errors.New("close failed")
	for _, test := range []struct {
		name     string
		listener net.Listener
		wantErr  string
	}{
		{name: "nil listener is ignored"},
		{name: "closed listener is ignored", listener: fakeListener{closeErr: net.ErrClosed}},
		{
			name:     "failure carries the operation",
			listener: fakeListener{closeErr: cause},
			wantErr:  "close gRPC listener: close failed",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			err := lifecycle.CloseListener("close gRPC listener", test.listener)

			// then
			if errorText(err) != test.wantErr {
				t.Errorf(
					"CloseListener() = %q, want %q",
					errorText(err),
					test.wantErr,
				)
			}
		})
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
