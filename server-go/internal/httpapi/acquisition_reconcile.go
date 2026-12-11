package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/store"
)

// Reconcile only an already-indexed file in the administrator's selected
// library. Never open a path supplied by Radarr, guess a mount mapping, or
// overwrite a manual association (including a deliberately removed one).
func (s *Server) reconcileImportedMovie(ctx context.Context, session store.DeviceSession, unlock, libraryID string, tmdbID int64, language string) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := s.store.FindPlayableTMDBMovie(ctx, session, unlock, tmdbID, time.Now()); err == nil {
		return "available"
	}
	if !s.acquisitionAllowed(ctx, session, unlock, "movie") {
		return "unavailable"
	}
	cfg, err := s.integrationConfig(ctx, session, unlock, "radarr")
	if err != nil {
		return "unavailable"
	}
	var movies []arrIdentity
	if cfg.api(ctx, http.MethodGet, "/movie", url.Values{"tmdbId": {strconv.FormatInt(tmdbID, 10)}}, nil, &movies) != nil {
		return "unavailable"
	}
	var movieID int64
	for _, movie := range movies {
		if movie.TMDB != tmdbID || !movie.HasFile || movie.ID <= 0 {
			continue
		}
		if movieID != 0 {
			return "ambiguous"
		}
		movieID = movie.ID
	}
	if movieID == 0 {
		return "file_unconfirmed"
	}
	var imported []struct {
		MovieID int64  `json:"movieId"`
		Path    string `json:"path"`
	}
	if cfg.api(ctx, http.MethodGet, "/moviefile", url.Values{"movieId": {strconv.FormatInt(movieID, 10)}}, nil, &imported) != nil {
		return "unavailable"
	}
	files, err := s.store.Files(ctx, libraryID)
	if err != nil {
		return "unavailable"
	}
	itemID := ""
	for _, file := range imported {
		if file.MovieID != movieID || !filepath.IsAbs(file.Path) || filepath.Clean(file.Path) != file.Path {
			continue
		}
		local := configuredAcquisitionLocalPath(file.Path, s.mediaRoot)
		if local == "" {
			continue
		}
		record, ok := files[local]
		if !ok || record.Missing || record.ItemID == "" {
			continue
		}
		if itemID != "" && itemID != record.ItemID {
			return "ambiguous"
		}
		itemID = record.ItemID
	}
	if itemID == "" {
		return "path_not_indexed"
	}
	item, err := s.store.GetCatalogItem(ctx, session, unlock, itemID, time.Now())
	if err != nil || item.LibraryID != libraryID || item.Kind != "movie" || item.ParentID != nil || !item.CanPlay {
		return "unavailable"
	}
	if item.TMDB != nil {
		if item.TMDB.ID == tmdbID {
			return "available"
		}
		return "existing_association"
	}
	switch language {
	case "fr", "en", "de", "es", "it", "nl", "pt", "ja":
	default:
		language = "en"
	}
	nonce, encrypted, err := s.store.ReadProviderCredential(ctx, session, unlock, "tmdb", time.Now())
	if err != nil || s.vault == nil {
		return "unavailable"
	}
	plain, err := s.vault.Unseal("tmdb", nonce, encrypted)
	if err != nil {
		return "unavailable"
	}
	defer clear(plain)
	req, err := providerCheckRequest(ctx, "tmdb", string(plain))
	if err != nil {
		return "unavailable"
	}
	req.URL.Path = "/3/movie/" + strconv.FormatInt(tmdbID, 10)
	q := req.URL.Query()
	q.Set("language", language)
	req.URL.RawQuery = q.Encode()
	resp, err := providerHTTP.Do(req)
	if err != nil {
		return "unavailable"
	}
	defer resp.Body.Close()
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var details automaticTMDBResult
	if err != nil || resp.StatusCode != 200 || len(raw) > limit || json.Unmarshal(raw, &details) != nil ||
		details.ID != tmdbID || details.Adult == nil || *details.Adult {
		return "unavailable"
	}
	title := strings.TrimSpace(details.Title)
	if title == "" || utf8.RuneCountInString(title) > 512 || utf8.RuneCountInString(details.OriginalTitle) > 512 ||
		utf8.RuneCountInString(details.Overview) > 12000 || len(details.ReleaseDate) > 10 {
		return "unavailable"
	}
	poster := details.PosterPath
	if !artworkPath.MatchString(poster) {
		poster = ""
	}
	snapshot := &store.TMDBSnapshot{ID: tmdbID, Title: title, OriginalTitle: details.OriginalTitle,
		Overview: details.Overview, Date: details.ReleaseDate, PosterPath: poster, Language: language}
	if err := s.store.SetAutomaticTMDBMetadata(ctx, session, unlock, itemID, "movie", snapshot, time.Now()); err != nil {
		return "association_not_changed"
	}
	if _, err := s.store.FindPlayableTMDBMovie(ctx, session, unlock, tmdbID, time.Now()); err != nil {
		return "unavailable"
	}
	return "available"
}
