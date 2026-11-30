// Package engine talks to stream-rust over its Unix socket.
//
// The full gRPC client is generated from
// contracts/protobuf/lartheca/engine/v1/engine.proto (see `make proto`).
// Until it is wired in, Prober only checks that the engine accepts
// connections, which is what the health endpoint and s6 readiness need.
package engine

import (
	"context"
	"net"
)

// Status is the engine state reported by /api/v1/health.
type Status string

const (
	StatusUp   Status = "up"
	StatusDown Status = "down"
)

// Checker reports whether the media engine is reachable.
type Checker interface {
	Check(ctx context.Context) Status
}

// Prober dials the engine socket.
type Prober struct {
	Socket string
}

func (p Prober) Check(ctx context.Context) Status {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", p.Socket)
	if err != nil {
		return StatusDown
	}
	_ = conn.Close()
	return StatusUp
}
