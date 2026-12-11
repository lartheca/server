package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/store"
)

var discoverySlots = make(chan struct{}, 2)

type discoveryItem struct {
	ID         int64   `json:"tmdb_id"`
	Kind       string  `json:"kind"`
	Title      string  `json:"title"`
	Overview   string  `json:"overview"`
	Date       string  `json:"date"`
	Rating     float64 `json:"rating"`
	CanRequest bool    `json:"can_request"`
	PosterID   string  `json:"poster_id,omitempty"`
	BackdropID string  `json:"backdrop_id,omitempty"`
}

type tmdbResult struct {
	Page       int `json:"page"`
	TotalPages int `json:"total_pages"`
	Results    []struct {
		ID           int64   `json:"id"`
		Adult        *bool   `json:"adult"`
		Title        string  `json:"title"`
		Name         string  `json:"name"`
		Overview     string  `json:"overview"`
		ReleaseDate  string  `json:"release_date"`
		FirstAirDate string  `json:"first_air_date"`
		VoteAverage  float64 `json:"vote_average"`
		PosterPath   string  `json:"poster_path"`
		BackdropPath string  `json:"backdrop_path"`
	} `json:"results"`
}

func (s *Server) discoverMedia(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	kind := r.URL.Query().Get("kind")
	media := "movie"
	if kind == "series" {
		media = "tv"
	} else if kind != "movie" {
		writeProblem(w, 400, "Invalid discovery kind", "")
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	page := 1
	var err error
	if value := r.URL.Query().Get("page"); value != "" {
		page, err = strconv.Atoi(value)
	}
	if err != nil || page < 1 || page > 20 || utf8.RuneCountInString(query) > 100 {
		writeProblem(w, 400, "Invalid discovery query", "")
		return
	}
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock[0], kind) {
		writeProblem(w, 403, "No accessible library for this media kind", "")
		return
	}
	nonce, encrypted, err := s.store.DiscoveryCredential(r.Context(), session, unlock[0], time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Discovery requires an unrestricted unlocked profile", "")
		return
	}
	if err != nil || len(encrypted) == 0 || s.vault == nil {
		writeProblem(w, 503, "Discovery unavailable", "")
		return
	}
	select {
	case discoverySlots <- struct{}{}:
		defer func() { <-discoverySlots }()
	default:
		writeProblem(w, 429, "Discovery busy", "")
		return
	}
	plain, err := s.vault.Unseal("tmdb", nonce, encrypted)
	if err != nil {
		writeProblem(w, 503, "Discovery unavailable", "")
		return
	}
	defer clear(plain)
	req, err := providerCheckRequest(r.Context(), "tmdb", string(plain))
	if err != nil {
		writeProblem(w, 503, "Discovery unavailable", "")
		return
	}
	values := req.URL.Query()
	values.Set("page", strconv.Itoa(page))
	values.Set("include_adult", "false")
	language := r.URL.Query().Get("language")
	if personal, err := s.store.ProfileLanguage(r.Context(), session, unlock[0], time.Now()); err == nil && personal != "" {
		language = personal
	}
	switch language {
	case "fr", "en", "de", "es", "it", "pt", "nl", "ja":
		values.Set("language", language)
	}
	if query == "" {
		req.URL.Path = "/3/discover/" + media
		values.Set("sort_by", "popularity.desc")
	} else {
		req.URL.Path = "/3/search/" + media
		values.Set("query", query)
	}
	req.URL.RawQuery = values.Encode()
	response, err := providerHTTP.Do(req)
	if err != nil {
		writeProblem(w, 503, "Discovery unavailable", "")
		return
	}
	defer response.Body.Close()
	if response.StatusCode == 429 {
		writeProblem(w, 429, "Provider rate limited", "")
		return
	}
	if response.StatusCode != 200 {
		writeProblem(w, 503, "Discovery unavailable", "")
		return
	}
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	var result tmdbResult
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &result) != nil || result.Page != page || len(result.Results) > 20 {
		writeProblem(w, 503, "Invalid provider response", "")
		return
	}
	items := make([]discoveryItem, 0, len(result.Results))
	for _, item := range result.Results {
		if item.ID <= 0 || item.Adult == nil || *item.Adult {
			continue
		}
		title, date := item.Title, item.ReleaseDate
		if kind == "series" {
			title, date = item.Name, item.FirstAirDate
		}
		if title == "" {
			continue
		}
		items = append(items, discoveryItem{ID: item.ID, Kind: kind, Title: title,
			Overview: item.Overview, Date: date, Rating: item.VoteAverage,
			PosterID:   registerArtwork(item.PosterPath, "w342", session.ID, unlock[0]),
			BackdropID: registerArtwork(item.BackdropPath, "w780", session.ID, unlock[0])})
	}
	// Recheck authorization after the external request, before releasing data.
	if _, _, err := s.store.DiscoveryCredential(r.Context(), session, unlock[0], time.Now()); err != nil || !s.discoveryLibraryAvailable(r.Context(), session, unlock[0], kind) {
		writeProblem(w, 403, "Profile authorization changed", "")
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "page": page, "total_pages": min(max(result.TotalPages, 0), 20)})
}

func (s *Server) discoveryLibraryAvailable(ctx context.Context, session store.DeviceSession, unlock, kind string) bool {
	mediaType := ""
	switch kind {
	case "movie":
		mediaType = "movies"
	case "series":
		mediaType = "series"
	default:
		return false
	}
	libraries, err := s.store.ListVisibleLibraries(ctx, session, unlock, time.Now())
	if err != nil {
		return false
	}
	for _, library := range libraries {
		if library.Universe == "video" && library.MediaType == mediaType {
			return true
		}
	}
	return false
}
