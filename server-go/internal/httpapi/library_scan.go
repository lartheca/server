package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/lartheca/server/server-go/internal/library"
	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) scanManagedLibrary(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()

	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	item, err := s.store.ManagedScanLibrary(r.Context(), session, unlock, r.PathValue("libraryId"), time.Now())
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	var acquisitionID int64
	if raw := r.URL.Query().Get("acquisition_tmdb_id"); raw != "" {
		acquisitionID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || acquisitionID <= 0 || acquisitionID > 2147483647 || item.MediaType != "movies" {
			writeProblem(w, 400, "Invalid acquisition movie identity", "")
			return
		}
	}
	if s.mediaRoot == "" {
		writeProblem(w, 503, "Media root unavailable", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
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
	if _, err := s.store.ManagedScanLibrary(r.Context(), session, unlock, item.ID, time.Now()); err != nil {
		libraryConfigurationError(w, err)
		return
	}
	reconciliation := ""
	if acquisitionID > 0 {
		reconciliation = s.reconcileImportedMovie(ctx, session, unlock, item.ID, acquisitionID, r.URL.Query().Get("language"))
	}
	var metadata automaticTMDBReport
	if item.Universe != "adult" && (item.MediaType == "movies" || item.MediaType == "series") {
		metadata = s.associateScannedTMDB(ctx, session, unlock, item.ID, r.URL.Query().Get("language"))
	}
	if acquisitionID > 0 {
		if _, err := s.store.FindPlayableTMDBMovie(ctx, session, unlock, acquisitionID, time.Now()); err == nil {
			reconciliation = "available"
		}
	}
	out := map[string]any{
		"tmdb_matched": metadata.Matched, "tmdb_unmatched": metadata.Unmatched,
		"tmdb_deferred": metadata.Deferred, "tmdb_errors": metadata.Errors,
		"added": report.Added, "updated": report.Updated,
		"unchanged": report.Unchanged, "missing": report.Missing,
		"skipped": report.Skipped, "errors": len(report.FileErrors),
	}
	if reconciliation != "" {
		out["acquisition_reconciliation"] = reconciliation
	}
	writeJSON(w, 200, out)
}

func (s *Server) listVisibleLibraries(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	values := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(values) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	items, err := s.store.ListVisibleLibraries(r.Context(), session, values[0], time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Catalogue access denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Library lookup failed", "")
		return
	}
	writeJSON(w, 200, items)
}
