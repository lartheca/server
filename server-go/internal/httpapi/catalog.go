package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) catalogItems(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	lib, parent := r.PathValue("libraryId"), r.PathValue("itemId")
	cursor := r.URL.Query().Get("cursor")
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			writeProblem(w, 400, "Invalid page size", "")
			return
		}
		limit = n
	}
	if (lib != "" && !accountCursor.MatchString(lib)) ||
		(parent != "" && !accountCursor.MatchString(parent)) ||
		(cursor != "" && !accountCursor.MatchString(cursor)) {
		writeProblem(w, 400, "Invalid catalogue identifier", "")
		return
	}
	page, err := s.store.ListCatalogItems(r.Context(), session, unlock[0], lib, parent, cursor, limit, time.Now())
	if err != nil {
		catalogError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	for i := range page.Items {
		attachCatalogArtwork(&page.Items[i], session.ID, unlock[0])
	}
	writeJSON(w, 200, page)
}

func (s *Server) catalogItem(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	id := r.PathValue("itemId")
	if !accountCursor.MatchString(id) {
		writeProblem(w, 400, "Invalid catalogue identifier", "")
		return
	}
	item, err := s.store.GetCatalogItem(r.Context(), session, unlock[0], id, time.Now())
	if err != nil {
		catalogError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	attachCatalogArtwork(&item, session.ID, unlock[0])
	writeJSON(w, 200, item)
}

func attachCatalogArtwork(item *store.CatalogItem, session, unlock string) {
    if item.TMDB != nil {
        item.TMDB.PosterID = registerArtwork(item.TMDB.PosterPath, "w342", session, unlock)
    }
}

func catalogError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrSessionDenied):
		writeProblem(w, 403, "Catalogue access denied", "")
	case errors.Is(err, store.ErrLibraryNotFound):
		writeProblem(w, 404, "Media not found", "")
	case errors.Is(err, store.ErrLibraryInvalid):
		writeProblem(w, 400, "Invalid catalogue request", "")
	default:
		writeProblem(w, 500, "Catalogue lookup failed", "")
	}
}

func (s *Server) catalogTMDBMovie(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok { return }
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if err != nil || id <= 0 || id > 2147483647 {
		writeProblem(w, 400, "Invalid TMDB identifier", "")
		return
	}
	item, err := s.store.FindPlayableTMDBMovie(r.Context(), session, unlock[0], id, time.Now())
	if err != nil { catalogError(w, err); return }
	w.Header().Set("Cache-Control", "no-store")
	attachCatalogArtwork(&item, session.ID, unlock[0])
	writeJSON(w, 200, item)
}
