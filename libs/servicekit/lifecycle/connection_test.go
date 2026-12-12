package lifecycle_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/lifecycle"
)

var _ lifecycle.Connection = (*grpc.ClientConn)(nil)

// fakeConnection reports states in order and then blocks state changes until
// the caller's context is done.
type fakeConnection struct {
	states    []connectivity.State
	connected bool
}

func (connection *fakeConnection) Connect() { connection.connected = true }

func (connection *fakeConnection) GetState() connectivity.State { return connection.states[0] }

func (connection *fakeConnection) WaitForStateChange(
	ctx context.Context,
	_ connectivity.State,
) bool {
	if len(connection.states) > 1 {
		connection.states = connection.states[1:]
		return true
	}
	<-ctx.Done()
	return false
}

func TestWaitForConnection(t *testing.T) {
	for _, test := range []struct {
		name    string
		states  []connectivity.State
		wantErr error
	}{
		{
			name:   "ready after connecting",
			states: []connectivity.State{connectivity.Idle, connectivity.Connecting, connectivity.Ready},
		},
		{
			name:    "shutdown fails",
			states:  []connectivity.State{connectivity.Connecting, connectivity.Shutdown},
			wantErr: errors.New("connection entered shutdown"),
		},
		{
			name:    "context deadline fails",
			states:  []connectivity.State{connectivity.TransientFailure},
			wantErr: context.DeadlineExceeded,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			connection := &fakeConnection{states: test.states}
			ctx, cancel := context.WithTimeout(
				context.Background(),
				20*time.Millisecond,
			)
			defer cancel()

			// when
			err := lifecycle.WaitForConnection(ctx, connection)

			// then
			if !connection.connected {
				t.Error("WaitForConnection() did not start connecting")
			}
			if errorText(err) != errorText(test.wantErr) {
				t.Errorf("WaitForConnection() = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestInternalDialTarget(t *testing.T) {
	for _, test := range []struct {
		name    string
		address net.Addr
		want    string
		wantErr bool
	}{
		{name: "unspecified IPv4", address: testAddress("0.0.0.0:1234"), want: "127.0.0.1:1234"},
		{name: "unspecified IPv6", address: testAddress("[::]:1234"), want: "[::1]:1234"},
		{name: "specific host", address: testAddress("127.0.0.2:1234"), want: "127.0.0.2:1234"},
		{name: "non-TCP address", address: testAddress("/tmp/socket"), wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			got, err := lifecycle.InternalDialTarget(test.address)

			// then
			if got != test.want || (err != nil) != test.wantErr {
				t.Errorf(
					"InternalDialTarget(%s) = (%q, %v), want %q",
					test.address,
					got,
					err,
					test.want,
				)
			}
		})
	}
}

type testAddress string

func (address testAddress) Network() string { return "tcp" }

func (address testAddress) String() string { return string(address) }
