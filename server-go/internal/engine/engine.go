// Package engine talks to stream-rust over gRPC on its Unix socket.
//
// The client is generated from
// contracts/protobuf/lartheca/engine/v1/engine.proto into internal/gen
// (`make proto`).
package engine

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	enginev1 "github.com/lartheca/server/server-go/internal/gen/enginev1"
)

// Status is the engine state reported by /api/v1/health.
type Status string

const (
	StatusUp   Status = "up"
	StatusDown Status = "down"
)

// Checker reports whether the media engine is working.
type Checker interface {
	Check(ctx context.Context) Status
}

// Dial returns a client for the engine socket. The connection is made lazily,
// on the first call. The socket is local to the container and only reachable
// by its processes, so it carries no transport security.
func Dial(socket string) (*grpc.ClientConn, error) {
	// The "unix:" target makes grpc-go send ":authority: localhost", which the
	// engine's HTTP/2 server requires.
	return grpc.NewClient("unix:"+socket,
		grpc.WithTransportCredentials(insecure.NewCredentials()))
}

// Prober checks the engine by calling its Health RPC.
type Prober struct {
	Socket string
}

// Check is up only when the engine answers Health: a socket that accepts
// connections but does not serve the engine contract is down.
func (p Prober) Check(ctx context.Context) Status {
	conn, err := Dial(p.Socket)
	if err != nil {
		return StatusDown
	}
	defer conn.Close()
	if _, err := enginev1.NewEngineServiceClient(conn).Health(ctx, &enginev1.HealthRequest{}); err != nil {
		return StatusDown
	}
	return StatusUp
}
