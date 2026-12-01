package main

import (
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestShutdownClosesStreamsStillOpen(t *testing.T) {
	started := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done() // a stream that never ends by itself
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	resp, err := http.Get("http://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-started

	if err := shutdown(srv, 50*time.Millisecond); err != nil {
		_ = srv.Close()
		t.Fatalf("shutdown = %v, want nil: an open stream is not a failure", err)
	}
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Error("stream ended cleanly, want it cut")
	}
}
