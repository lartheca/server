package engine

import (
	"context"
	"net"
	"path/filepath"
	"testing"
)

func TestProber(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "engine.sock")
	p := Prober{Socket: sock}

	if got := p.Check(context.Background()); got != StatusDown {
		t.Fatalf("no listener: got %q, want down", got)
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	if got := p.Check(context.Background()); got != StatusUp {
		t.Fatalf("with listener: got %q, want up", got)
	}
}
