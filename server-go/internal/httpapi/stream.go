package httpapi

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// NewStreamProxy forwards /stream/ requests to the media engine's HTTP Unix
// socket, so the container exposes a single port. The engine checks the
// streaming token itself; the proxy only relays bytes (Range headers, 206
// responses) without buffering.
func NewStreamProxy(socket string, log *slog.Logger) http.Handler {
	target := &url.URL{Scheme: "http", Host: "lartheca-engine"}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	// Flush immediately: video is streamed, not buffered.
	proxy.FlushInterval = -1
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Context().Err() != nil {
			return // client went away (seek, stop): not an error
		}
		log.Warn("stream proxy error", "path", r.URL.Path, "err", err)
		http.Error(w, "media engine unavailable", http.StatusBadGateway)
	}
	inner := proxy.Director
	proxy.Director = func(r *http.Request) {
		inner(r)
		// The engine does not need to know the client; don't leak it either.
		r.Header.Del("Cookie")
		r.Header.Set("X-Forwarded-Proto", "http")
	}
	return proxy
}
