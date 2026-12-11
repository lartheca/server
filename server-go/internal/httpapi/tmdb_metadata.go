package httpapi

import (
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

func (s *Server) editTMDBMetadata(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	id := r.PathValue("itemId")
	if !accountCursor.MatchString(id) {
		writeProblem(w, 400, "Invalid media identifier", "")
		return
	}
	configured, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, "tmdb", time.Now())
	if err != nil {
		tmdbMetadataError(w, err)
		return
	}
	item, err := s.store.GetCatalogItem(r.Context(), session, unlock, id, time.Now())
	if err != nil {
		catalogError(w, err)
		return
	}
	if item.ParentID != nil || (item.Kind != "movie" && item.Kind != "series") {
		writeProblem(w, 400, "Only movies and series can be identified", "")
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.store.SetTMDBMetadata(r.Context(), session, unlock, id, item.Kind, nil, time.Now()); err != nil {
			tmdbMetadataError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	var in struct {
		ID       int64  `json:"tmdb_id"`
		Language string `json:"language"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if in.ID <= 0 || in.ID > 2147483647 {
		writeProblem(w, 400, "Invalid TMDB identifier", "")
		return
	}
	if in.Language == "" {
		in.Language = "en"
	}
	switch in.Language {
	case "fr", "en", "de", "es", "it", "pt", "nl", "ja":
	default:
		writeProblem(w, 400, "Invalid metadata language", "")
		return
	}
	if !configured || s.vault == nil {
		writeProblem(w, 503, "TMDB is not configured", "")
		return
	}
	select {
	case discoverySlots <- struct{}{}:
		defer func() { <-discoverySlots }()
	default:
		writeProblem(w, 429, "Discovery busy", "")
		return
	}
	nonce, encrypted, err := s.store.ReadProviderCredential(r.Context(), session, unlock, "tmdb", time.Now())
	if err != nil {
		tmdbMetadataError(w, err)
		return
	}
	plain, err := s.vault.Unseal("tmdb", nonce, encrypted)
	if err != nil {
		writeProblem(w, 503, "TMDB unavailable", "")
		return
	}
	defer clear(plain)
	req, err := providerCheckRequest(r.Context(), "tmdb", string(plain))
	if err != nil {
		writeProblem(w, 503, "TMDB unavailable", "")
		return
	}
	kind := "movie"
	if item.Kind == "series" {
		kind = "tv"
	}
	req.URL.Path = "/3/" + kind + "/" + strconv.FormatInt(in.ID, 10)
	q := req.URL.Query()
	q.Set("language", in.Language)
	req.URL.RawQuery = q.Encode()
	response, err := providerHTTP.Do(req)
	if err != nil {
		writeProblem(w, 503, "TMDB unavailable", "")
		return
	}
	defer response.Body.Close()
	if response.StatusCode == 429 {
		writeProblem(w, 429, "Provider rate limited", "")
		return
	}
	if response.StatusCode == 404 {
		writeProblem(w, 422, "TMDB media not found", "")
		return
	}
	if response.StatusCode != 200 {
		writeProblem(w, 503, "TMDB unavailable", "")
		return
	}
	var details struct {
		tmdbDetails
		ReleaseDate  string `json:"release_date"`
		FirstAirDate string `json:"first_air_date"`
		PosterPath   string `json:"poster_path"`
	}
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &details) != nil ||
		details.ID != in.ID || details.Adult == nil || *details.Adult {
		writeProblem(w, 422, "TMDB media unavailable or restricted", "")
		return
	}
	title, original, date := details.Title, details.OriginalTitle, details.ReleaseDate
	if kind == "tv" {
		title, original, date = details.Name, details.OriginalName, details.FirstAirDate
	}
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > 512 || utf8.RuneCountInString(original) > 512 ||
		utf8.RuneCountInString(details.Overview) > 12000 || len(date) > 10 {
		writeProblem(w, 422, "Invalid provider metadata", "")
		return
	}
	poster := details.PosterPath
	if !artworkPath.MatchString(poster) {
		poster = ""
	}
	snapshot := &store.TMDBSnapshot{ID: in.ID, Title: title, OriginalTitle: original,
		Overview: details.Overview, Date: date, PosterPath: poster, Language: in.Language}
	if err := s.store.SetTMDBMetadata(r.Context(), session, unlock, id, item.Kind, snapshot, time.Now()); err != nil {
		tmdbMetadataError(w, err)
		return
	}
	w.WriteHeader(204)
}

func tmdbMetadataError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrAppearanceDenied), errors.Is(err, store.ErrSessionDenied):
		writeProblem(w, 403, "Administrator profile required", "")
	case errors.Is(err, store.ErrLibraryNotFound):
		writeProblem(w, 404, "Media not found or authorization changed", "")
	case errors.Is(err, store.ErrLibraryInvalid):
		writeProblem(w, 400, "Invalid metadata request", "")
	default:
		writeProblem(w, 503, "Metadata operation unavailable", "")
	}
}
