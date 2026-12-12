package lifecycle

import (
	"context"
	"errors"
	"net"

	"google.golang.org/grpc/connectivity"
)

// Connection is the state surface of *grpc.ClientConn.
type Connection interface {
	Connect()
	GetState() connectivity.State
	WaitForStateChange(context.Context, connectivity.State) bool
}

// WaitForConnection starts connecting and returns once connection is ready. It
// fails when the connection shuts down or ctx is done first.
func WaitForConnection(ctx context.Context, connection Connection) error {
	connection.Connect()
	for {
		state := connection.GetState()
		if state == connectivity.Ready {
			return nil
		}
		if state == connectivity.Shutdown {
			return errors.New("connection entered shutdown")
		}
		if !connection.WaitForStateChange(ctx, state) {
			return ctx.Err()
		}
	}
}

// InternalDialTarget returns a host:port target for address, mapping the
// unspecified IPv4 and IPv6 addresses to their loopback addresses.
func InternalDialTarget(address net.Addr) (string, error) {
	host, port, err := net.SplitHostPort(address.String())
	if err != nil {
		return "", errors.New("listener address is not TCP host:port")
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			host = "127.0.0.1"
		} else {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, port), nil
}
