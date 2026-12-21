package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/store"
)

type automaticTMDBResult struct {
	ID            int64
	Adult         *bool
	Title         string
	Name          string
	OriginalTitle string `json:"original_title"`
	OriginalName  string `json:"original_name"`
	ReleaseDate   string `json:"release_date"`
	FirstAirDate  string `json:"first_air_date"`
	Overview      string
	PosterPath    string `json:"poster_path"`
}

type automaticTMDBPage struct {
	Page       int
	TotalPages int `json:"total_pages"`
	Results    []automaticTMDBResult
}

func matchingTitle(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// Exact normalized title (localized or original), exact release year, one
// unambiguous candidate. No popularity-based guesses or fuzzy matches.
func chooseAutomaticTMDB(item store.CatalogItem, page automaticTMDBPage, language string) *store.TMDBSnapshot {
	if item.Year == nil || page.Page != 1 || page.TotalPages != 1 || len(page.Results) > 20 {
		return nil
	}
	local := matchingTitle(item.Title)
	if local == "" || (item.Kind != "movie" && item.Kind != "series") {
		return nil
	}
	var found *store.TMDBSnapshot
	for _, result := range page.Results {
		title, original, date := result.Title, result.OriginalTitle, result.ReleaseDate
		if item.Kind == "series" {
			title, original, date = result.Name, result.OriginalName, result.FirstAirDate
		}
		if matchingTitle(title) != local && matchingTitle(original) != local {
			continue
		}
		release, err := time.Parse("2006-01-02", date)
		if err != nil || release.Year() != *item.Year {
			continue
		}
		if found != nil || result.Adult == nil || *result.Adult ||
			result.ID <= 0 || result.ID > 2147483647 ||
			strings.TrimSpace(title) == "" || utf8.RuneCountInString(title) > 512 ||
			utf8.RuneCountInString(original) > 512 ||
			utf8.RuneCountInString(result.Overview) > 12000 {
			return nil
		}
		poster := result.PosterPath
		if !artworkPath.MatchString(poster) {
			poster = ""
		}
		found = &store.TMDBSnapshot{ID: result.ID, Title: strings.TrimSpace(title),
			OriginalTitle: original, Date: date, Overview: result.Overview,
			PosterPath: poster, Language: language}
	}
	return found
}

type automaticTMDBReport struct {
	Matched   int
	Unmatched int
	Deferred  int
	Errors    int
}

// Best-effort within the authorized scan request, never a background
// credential/session cache. A failed provider cannot fail indexing.
func (s *Server) associateScannedTMDB(ctx context.Context, session store.DeviceSession, unlock, libraryID, language string) automaticTMDBReport {
	var report automaticTMDBReport
	switch language {
	case "fr", "en", "de", "es", "it", "nl", "pt", "ja":
	default:
		language = "en"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	items, err := s.store.ListAutomaticTMDBCandidates(ctx, session, unlock, libraryID, time.Now())
	if err != nil {
		report.Errors++
		return report
	}
	if len(items) == 0 {
		return report
	}
	configured, err := s.store.ProviderCredentialStatus(ctx, session, unlock, "tmdb", time.Now())
	if err != nil || !configured || s.vault == nil {
		report.Deferred = len(items)
		return report
	}
	select {
	case discoverySlots <- struct{}{}:
		defer func() { <-discoverySlots }()
	default:
		report.Deferred = len(items)
		return report
	}
	nonce, encrypted, err := s.store.ReadProviderCredential(ctx, session, unlock, "tmdb", time.Now())
	if err != nil {
		report.Deferred = len(items)
		return report
	}
	plain, err := s.vault.Unseal("tmdb", nonce, encrypted)
	if err != nil {
		report.Errors++
		return report
	}
	defer clear(plain)
	for i, candidate := range items {
		if ctx.Err() != nil {
			report.Deferred += len(items) - i
			break
		}
		configured, err := s.store.ProviderCredentialStatus(ctx, session, unlock, "tmdb", time.Now())
		if err != nil || !configured {
			report.Deferred += len(items) - i
			break
		}
		item, err := s.store.GetCatalogItem(ctx, session, unlock, candidate.ID, time.Now())
		if err != nil || item.LibraryID != libraryID || item.ParentID != nil || item.TMDB != nil ||
			item.Year == nil || candidate.Year == nil || *item.Year != *candidate.Year ||
			item.Kind != candidate.Kind || item.Title != candidate.Title ||
			utf8.RuneCountInString(item.Title) > 100 || strings.TrimSpace(item.Title) == "" {
			report.Deferred++
			continue
		}
		req, err := providerCheckRequest(ctx, "tmdb", string(plain))
		if err != nil {
			report.Errors++
			report.Deferred += len(items) - i - 1
			break
		}
		values := req.URL.Query()
		// The scanner commonly uses "Avengers - Endgame" where TMDB
		// uses a colon. Search by normalized words, then compare exactly.
		values.Set("query", matchingTitle(item.Title))
		values.Set("language", language)
		values.Set("include_adult", "false")
		values.Set("page", "1")
		if item.Kind == "movie" {
			req.URL.Path = "/3/search/movie"
			values.Set("year", strconv.Itoa(*item.Year))
		} else if item.Kind == "series" {
			req.URL.Path = "/3/search/tv"
			values.Set("first_air_date_year", strconv.Itoa(*item.Year))
		} else {
			report.Deferred++
			continue
		}
		req.URL.RawQuery = values.Encode()
		resp, err := providerHTTP.Do(req)
		if err != nil {
			report.Errors++
			report.Deferred += len(items) - i - 1
			break
		}
		const maxBody = 512 << 10
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		if resp.StatusCode != 200 || readErr != nil || len(raw) > maxBody {
			report.Errors++
			report.Deferred += len(items) - i - 1
			break
		}
		var page automaticTMDBPage
		if json.Unmarshal(raw, &page) != nil {
			report.Errors++
			continue
		}
		snapshot := chooseAutomaticTMDB(item, page, language)
		if snapshot == nil {
			report.Unmatched++
			continue
		}
		if err := s.store.SetAutomaticTMDBMetadata(ctx, session, unlock, item.ID, item.Kind, snapshot, time.Now()); err != nil {
			report.Deferred++
			continue
		}
		report.Matched++
	}
	return report
}
