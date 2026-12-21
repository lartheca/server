package httpapi

import (
	"net/http"
	"strconv"
	"time"
)

func (s *Server) personalizedHome(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	limit := 12
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 20 {
			writeProblem(w, 400, "Invalid shelf size", "")
			return
		}
		limit = n
	}
	page, err := s.store.GetPersonalizedHome(r.Context(), session, unlock[0], limit, time.Now())
	if err != nil {
		catalogError(w, err)
		return
	}
	for i := range page.Resume {
		attachCatalogArtwork(&page.Resume[i].CatalogItem, session.ID, unlock[0])
	}
	for i := range page.Recent {
		attachCatalogArtwork(&page.Recent[i].CatalogItem, session.ID, unlock[0])
	}
	for i := range page.Favorites {
		attachCatalogArtwork(&page.Favorites[i].CatalogItem, session.ID, unlock[0])
	}
	for i := range page.Watchlist {
		attachCatalogArtwork(&page.Watchlist[i].CatalogItem, session.ID, unlock[0])
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, page)
}
