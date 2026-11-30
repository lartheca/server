// Package httpapi exposes the public REST API described in
// contracts/openapi/lartheca.v1.yaml (ADR-0005).
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/engine"
)

// Version is set at build time with -ldflags.
var Version = "dev"

type Server struct {
	engine engine.Checker
	stream http.Handler
	log    *slog.Logger
}

func New(e engine.Checker, log *slog.Logger) *Server {
	return &Server{engine: e, log: log}
}

// WithStream mounts the media byte proxy under /stream/.
func (s *Server) WithStream(h http.Handler) *Server {
	s.stream = h
	return s
}

// Handler returns the routed API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	if s.stream != nil {
		mux.Handle("GET /stream/", s.stream)
		mux.Handle("HEAD /stream/", s.stream)
	}
	return mux
}

type healthResponse struct {
	Status  string        `json:"status"`
	Version string        `json:"version"`
	Engine  engine.Status `json:"engine"`
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	eng := s.engine.Check(ctx)
	resp := healthResponse{Status: "ok", Version: Version, Engine: eng}
	code := http.StatusOK
	if eng != engine.StatusUp {
		resp.Status = "degraded"
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, resp)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
