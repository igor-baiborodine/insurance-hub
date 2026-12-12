package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
)

// HTTPServer is the shutdown surface of *http.Server.
type HTTPServer interface {
	Shutdown(context.Context) error
	Close() error
}

// GRPCServer is the stop surface of *grpc.Server.
type GRPCServer interface {
	GracefulStop()
	Stop()
}

// ShutdownHTTP shuts server down within ctx and force-closes it when that
// fails. Errors are reported as "shutdown <name>" and "force close <name>";
// http.ErrServerClosed is ignored. A nil interface value is ignored, but an
// interface holding a nil *http.Server is not, so a caller that stores a
// concrete pointer checks it first.
func ShutdownHTTP(ctx context.Context, name string, server HTTPServer) error {
	if server == nil {
		return nil
	}
	err := server.Shutdown(ctx)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	shutdownErr := fmt.Errorf("shutdown %s: %w", name, err)
	if closeErr := server.Close(); closeErr != nil &&
		!errors.Is(closeErr, http.ErrServerClosed) {
		return errors.Join(shutdownErr, fmt.Errorf("force close %s: %w", name, closeErr))
	}
	return shutdownErr
}

// StopGRPC stops server gracefully until graceful is done, then forcibly. It
// returns a "stop gRPC server" error when neither stop finishes before overall
// is done. graceful should be derived from overall. A nil interface value is
// ignored, but an interface holding a nil *grpc.Server is not.
func StopGRPC(graceful, overall context.Context, server GRPCServer) error {
	if server == nil {
		return nil
	}
	stopped := make(chan struct{})
	go func() { server.GracefulStop(); close(stopped) }()
	select {
	case <-stopped:
		return nil
	case <-graceful.Done():
	}
	forced := make(chan struct{})
	go func() { server.Stop(); close(forced) }()
	select {
	case <-stopped:
	case <-forced:
	case <-overall.Done():
		return fmt.Errorf("stop gRPC server: %w", overall.Err())
	}
	return nil
}

// UnexpectedServeError describes a server named name that stopped serving
// before shutdown, with or without a cause.
func UnexpectedServeError(name string, err error) error {
	if err == nil {
		return fmt.Errorf("serve %s: stopped unexpectedly", name)
	}
	return fmt.Errorf("serve %s: %w", name, err)
}

// CloseListener closes listener and prefixes a failure with operation. A nil
// interface value and net.ErrClosed are ignored.
func CloseListener(operation string, listener net.Listener) error {
	if listener == nil {
		return nil
	}
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return nil
}
