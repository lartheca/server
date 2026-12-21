package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) movieProviderJSON(w http.ResponseWriter, r *http.Request, session store.DeviceSession, unlock, path string, out any) bool {
	nonce, encrypted, err := s.store.DiscoveryCredential(r.Context(), session, unlock, time.Now())
	if err != nil || len(encrypted) == 0 || s.vault == nil {
		writeProblem(w, 503, "Provider unavailable", "")
		return false
	}
	select {
	case discoverySlots <- struct{}{}:
		defer func() { <-discoverySlots }()
	default:
		writeProblem(w, 429, "Discovery busy", "")
		return false
	}
	plain, err := s.vault.Unseal("tmdb", nonce, encrypted)
	if err != nil {
		writeProblem(w, 503, "Provider unavailable", "")
		return false
	}
	defer clear(plain)
	req, err := providerCheckRequest(r.Context(), "tmdb", string(plain))
	if err != nil {
		writeProblem(w, 503, "Provider unavailable", "")
		return false
	}
	req.URL.Path = path
	values := req.URL.Query()
	lang := r.URL.Query().Get("language")
	if personal, err := s.store.ProfileLanguage(r.Context(), session, unlock, time.Now()); err == nil && personal != "" {
		lang = personal
	}
	switch lang {
	case "fr", "en", "de", "es", "it", "pt", "nl", "ja":
		values.Set("language", lang)
	}
	values.Set("include_adult", "false")
	req.URL.RawQuery = values.Encode()
	resp, err := providerHTTP.Do(req)
	if err != nil {
		writeProblem(w, 503, "Provider unavailable", "")
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		writeProblem(w, 503, "Provider unavailable", "")
		return false
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, out) != nil {
		writeProblem(w, 503, "Invalid provider response", "")
		return false
	}
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock, "movie") {
		writeProblem(w, 403, "Profile authorization changed", "")
		return false
	}
	return true
}

func (s *Server) savedMovieFlags(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	id, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 32)
	if err != nil || id <= 0 {
		writeProblem(w, 400, "Invalid movie identifier", "")
		return
	}
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock, "movie") {
		writeProblem(w, 403, "No accessible movie library", "")
		return
	}
	if r.Method == http.MethodGet {
		flags, err := s.store.GetSavedMovieFlags(r.Context(), session, unlock, id, time.Now())
		if err != nil {
			catalogError(w, err)
			return
		}
		writeJSON(w, 200, flags)
		return
	}
	var in struct {
		Favorite  *bool `json:"favorite"`
		Watchlist *bool `json:"watchlist"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if in.Favorite == nil || in.Watchlist == nil {
		writeProblem(w, 400, "Invalid movie flags", "")
		return
	}
	var movie struct {
		ID         int64  `json:"id"`
		Adult      *bool  `json:"adult"`
		Title      string `json:"title"`
		Date       string `json:"release_date"`
		PosterPath string `json:"poster_path"`
	}
	if !s.movieProviderJSON(w, r, session, unlock, "/3/movie/"+strconv.FormatInt(id, 10), &movie) {
		return
	}
	if movie.ID != id || movie.Adult == nil || *movie.Adult || movie.Title == "" {
		writeProblem(w, 404, "Movie unavailable", "")
		return
	}
	err = s.store.PutSavedMovie(r.Context(), session, unlock, store.SavedMovie{
		ID: id, Title: movie.Title, Date: movie.Date, PosterPath: movie.PosterPath,
		MediaFlags: store.MediaFlags{Favorite: *in.Favorite, Watchlist: *in.Watchlist},
	}, time.Now())
	if err != nil {
		catalogError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) savedMovies(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock, "movie") {
		writeProblem(w, 403, "No accessible movie library", "")
		return
	}
	rows, err := s.store.ListSavedMovies(r.Context(), session, unlock, 20, time.Now())
	if err != nil {
		catalogError(w, err)
		return
	}
	items := []map[string]any{}
	for _, movie := range rows {
		items = append(items, map[string]any{"tmdb_id": movie.ID, "kind": "movie", "title": movie.Title,
			"date": movie.Date, "poster_id": registerArtwork(movie.PosterPath, "w342", session.ID, unlock),
			"favorite": movie.Favorite, "watchlist": movie.Watchlist})
	}
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock, "movie") {
		writeProblem(w, 403, "Profile authorization changed", "")
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) movieCollection(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	id, err := strconv.ParseInt(r.PathValue("collectionId"), 10, 32)
	if err != nil || id <= 0 {
		writeProblem(w, 400, "Invalid collection identifier", "")
		return
	}
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock, "movie") {
		writeProblem(w, 403, "No accessible movie library", "")
		return
	}
	var collection struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Parts []struct {
			ID          int64   `json:"id"`
			Adult       *bool   `json:"adult"`
			Title       string  `json:"title"`
			ReleaseDate string  `json:"release_date"`
			PosterPath  string  `json:"poster_path"`
			VoteAverage float64 `json:"vote_average"`
		} `json:"parts"`
	}
	if !s.movieProviderJSON(w, r, session, unlock, "/3/collection/"+strconv.FormatInt(id, 10), &collection) {
		return
	}
	if collection.ID != id || collection.Name == "" {
		writeProblem(w, 404, "Collection unavailable", "")
		return
	}
	items := []discoveryItem{}
	for _, part := range collection.Parts {
		if part.Adult == nil || *part.Adult || part.ID <= 0 || part.Title == "" {
			continue
		}
		items = append(items, discoveryItem{ID: part.ID, Kind: "movie", Title: part.Title,
			Date: part.ReleaseDate, Rating: part.VoteAverage, PosterID: registerArtwork(part.PosterPath, "w342", session.ID, unlock)})
		if len(items) == 100 {
			break
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Date == "" {
			return false
		}
		if items[j].Date == "" {
			return true
		}
		return items[i].Date < items[j].Date
	})
	writeJSON(w, 200, map[string]any{"name": collection.Name, "items": items})
}
