package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/library"
)

// OperatorHandler is exclusively for the permission-0600 operator Unix
// socket. Never mount this handler on the device gateway or health listener.
func (s *Server) OperatorHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /libraries/{id}/scan", s.operatorScan)
	mux.HandleFunc("PUT /libraries/{id}/enabled", s.operatorEnable)
	return mux
}

func (s *Server) operatorScan(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.mediaRoot == "" {
		writeProblem(w, 503, "Library service unavailable", "")
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	items, err := s.store.OperatorLibraries(r.Context())
	if err != nil {
		writeProblem(w, 500, "Library lookup failed", "")
		return
	}
	for _, item := range items {
		if item.ID != r.PathValue("id") {
			continue
		}
		if !item.Enabled || item.Restricted || item.Universe != "video" ||
			(item.MediaType != "movies" && item.MediaType != "series") || len(item.Paths) == 0 {
			writeProblem(w, 409, "Library disabled or unsupported", "")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
		defer cancel()
		scanner := library.Scanner{Store: s.store, Log: s.log}
		report, err := scanner.Scan(ctx, library.Library{
			ID: item.ID, Universe: item.Universe, MediaType: item.MediaType,
			Paths: item.Paths, MediaRoot: s.mediaRoot,
		})
		if err != nil {
			writeProblem(w, 503, "Scan interrupted", "Partial catalogue changes may have been committed.")
			return
		}
		writeJSON(w, 200, map[string]int{
			"added": report.Added, "updated": report.Updated,
			"unchanged": report.Unchanged, "missing": report.Missing,
			"skipped": report.Skipped, "errors": len(report.FileErrors),
		})
		return
	}
	writeProblem(w, 404, "Library not found", "")
}

func (s *Server) operatorEnable(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblem(w, 503, "Library service unavailable", "")
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		writeProblem(w, 400, "Invalid activation", "")
		return
	}
	if err := s.store.OperatorSetLibraryEnabled(r.Context(), r.PathValue("id"), *in.Enabled); err != nil {
		libraryConfigurationError(w, err)
		return
	}
	w.WriteHeader(204)
}
