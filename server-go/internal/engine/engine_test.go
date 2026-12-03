package engine

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"

	enginev1 "github.com/lartheca/server/server-go/internal/gen/enginev1"
)

// socketPath returns a socket path short enough for every platform
// (macOS limits Unix socket paths to 104 bytes).
func socketPath(t *testing.T) string {
	dir, err := os.MkdirTemp("", "eng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "e.sock")
}

type fakeEngine struct {
	enginev1.UnimplementedEngineServiceServer
	err error
}

func (f fakeEngine) Health(context.Context, *enginev1.HealthRequest) (*enginev1.HealthResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &enginev1.HealthResponse{Version: "test"}, nil
}

func serveEngine(t *testing.T, sock string, impl enginev1.EngineServiceServer) {
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	enginev1.RegisterEngineServiceServer(srv, impl)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
}

func check(t *testing.T, sock string) Status {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return Prober{Socket: sock}.Check(ctx)
}

func TestNoEngineIsDown(t *testing.T) {
	if got := check(t, socketPath(t)); got != StatusDown {
		t.Fatalf("got %q, want down", got)
	}
}

func TestEngineAnsweringHealthIsUp(t *testing.T) {
	sock := socketPath(t)
	serveEngine(t, sock, fakeEngine{})
	if got := check(t, sock); got != StatusUp {
		t.Fatalf("got %q, want up", got)
	}
}

func TestEngineFailingHealthIsDown(t *testing.T) {
	sock := socketPath(t)
	serveEngine(t, sock, fakeEngine{err: errors.New("broken")})
	if got := check(t, sock); got != StatusDown {
		t.Fatalf("got %q, want down", got)
	}
}

// A socket that accepts connections but does not speak gRPC (a stale or
// foreign process) is not a working engine.
func TestNonGRPCListenerIsDown(t *testing.T) {
	sock := socketPath(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if got := check(t, sock); got != StatusDown {
		t.Fatalf("got %q, want down", got)
	}
}
