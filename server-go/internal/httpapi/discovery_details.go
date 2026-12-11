package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

type tmdbCredit struct {
	Name        string `json:"name"`
	Character   string `json:"character"`
	Job         string `json:"job"`
	Department  string `json:"department"`
	ProfilePath string `json:"profile_path"`
}

type tmdbVideo struct {
	Key      string `json:"key"`
	Site     string `json:"site"`
	Type     string `json:"type"`
	Official bool   `json:"official"`
	Language string `json:"iso_639_1"`
}

var youtubeTrailerKey = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

func preferredTrailer(videos []tmdbVideo, language string) tmdbVideo {
	var best tmdbVideo
	score := -1
	for _, v := range videos {
		if v.Site != "YouTube" || v.Type != "Trailer" || !youtubeTrailerKey.MatchString(v.Key) {
			continue
		}
		rank := 0
		if v.Language == language && language != "" {
			rank += 100
		} else if v.Language == "en" {
			rank += 10
		}
		if v.Official {
			rank++
		}
		if rank > score {
			best, score = v, rank
		}
	}
	return best
}

func selectTrailer(videos []tmdbVideo, language string) string {
	return preferredTrailer(videos, language).Key
}

type tmdbDetails struct {
	BackdropPath string  `json:"backdrop_path"`
	VoteAverage  float64 `json:"vote_average"`
	Videos       struct {
		Results []tmdbVideo `json:"results"`
	} `json:"videos"`

	ID             int64  `json:"id"`
	Adult          *bool  `json:"adult"`
	Title          string `json:"title"`
	Name           string `json:"name"`
	OriginalTitle  string `json:"original_title"`
	OriginalName   string `json:"original_name"`
	Overview       string `json:"overview"`
	Tagline        string `json:"tagline"`
	Runtime        int    `json:"runtime"`
	EpisodeRunTime []int  `json:"episode_run_time"`
	Genres         []struct {
		Name string `json:"name"`
	} `json:"genres"`
	Studios []struct {
		Name string `json:"name"`
	} `json:"production_companies"`
	Collection *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"belongs_to_collection"`
	Credits struct {
		Cast []tmdbCredit `json:"cast"`
		Crew []tmdbCredit `json:"crew"`
	} `json:"credits"`
	Similar         tmdbResult `json:"similar"`
	Recommendations tmdbResult `json:"recommendations"`
}

func (s *Server) discoveryDetails(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	kind := r.PathValue("kind")
	media := "movie"
	if kind == "series" {
		media = "tv"
	} else if kind != "movie" {
		writeProblem(w, 400, "Invalid media kind", "")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, 400, "Invalid media identifier", "")
		return
	}
	if !s.discoveryLibraryAvailable(r.Context(), session, unlock[0], kind) {
		writeProblem(w, 403, "No accessible library for this media kind", "")
		return
	}
	nonce, encrypted, err := s.store.DiscoveryCredential(r.Context(), session, unlock[0], time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Discovery denied", "")
		return
	}
	if err != nil || len(encrypted) == 0 || s.vault == nil {
		writeProblem(w, 503, "Provider unavailable", "")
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
		writeProblem(w, 503, "Provider unavailable", "")
		return
	}
	defer clear(plain)
	req, err := providerCheckRequest(r.Context(), "tmdb", string(plain))
	if err != nil {
		writeProblem(w, 503, "Provider unavailable", "")
		return
	}
	req.URL.Path = "/3/" + media + "/" + strconv.FormatInt(id, 10)
	values := req.URL.Query()
	values.Set("append_to_response", "credits,similar,recommendations,videos")
	values.Set("include_video_language", "en,fr,de,es,it,pt,nl,ja")
	language := r.URL.Query().Get("language")
	if personal, err := s.store.ProfileLanguage(r.Context(), session, unlock[0], time.Now()); err == nil && personal != "" {
		language = personal
	}
	values.Set("include_adult", "false")
	switch language {
	case "fr", "en", "de", "es", "it", "pt", "nl", "ja":
		values.Set("language", language)
	}
	req.URL.RawQuery = values.Encode()
	response, err := providerHTTP.Do(req)
	if err != nil {
		writeProblem(w, 503, "Provider unavailable", "")
		return
	}
	defer response.Body.Close()
	if response.StatusCode == 429 {
		writeProblem(w, 429, "Provider rate limited", "")
		return
	}
	if response.StatusCode != 200 {
		writeProblem(w, 503, "Provider unavailable", "")
		return
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	var details tmdbDetails
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &details) != nil || details.ID != id || details.Adult == nil || *details.Adult {
		writeProblem(w, 503, "Details unavailable", "")
		return
	}
	if _, _, err := s.store.DiscoveryCredential(r.Context(), session, unlock[0], time.Now()); err != nil || !s.discoveryLibraryAvailable(r.Context(), session, unlock[0], kind) {
		writeProblem(w, 403, "Profile authorization changed", "")
		return
	}
	title, original, runtime := details.Title, details.OriginalTitle, details.Runtime
	if kind == "series" {
		title, original = details.Name, details.OriginalName
		if len(details.EpisodeRunTime) > 0 {
			runtime = details.EpisodeRunTime[0]
		}
	}
	genres, studios := []string{}, []string{}
	for _, g := range details.Genres[:min(len(details.Genres), 20)] {
		genres = append(genres, g.Name)
	}
	for _, g := range details.Studios[:min(len(details.Studios), 20)] {
		studios = append(studios, g.Name)
	}
	credits := func(source []tmdbCredit, maxCount int, cast bool) []map[string]string {
		out := []map[string]string{}
		for _, person := range source {
			if person.Name == "" {
				continue
			}
			role := person.Job
			if cast {
				role = person.Character
			}
			out = append(out, map[string]string{"name": person.Name, "role": role, "department": person.Department, "portrait_id": registerArtwork(person.ProfilePath, "w185", session.ID, unlock[0])})
			if len(out) >= maxCount {
				break
			}
		}
		return out
	}
	related := func(source tmdbResult) []discoveryItem {
		out := []discoveryItem{}
		for _, item := range source.Results {
			if item.ID <= 0 || item.ID == id || item.Adult == nil || *item.Adult {
				continue
			}
			name, date := item.Title, item.ReleaseDate
			if kind == "series" {
				name, date = item.Name, item.FirstAirDate
			}
			if name == "" {
				continue
			}
			out = append(out, discoveryItem{ID: item.ID, Kind: kind, Title: name, Overview: item.Overview, Date: date, Rating: item.VoteAverage, PosterID: registerArtwork(item.PosterPath, "w342", session.ID, unlock[0]), BackdropID: registerArtwork(item.BackdropPath, "w780", session.ID, unlock[0])})
			if len(out) >= 12 {
				break
			}
		}
		return out
	}
	collection := ""
	var collectionID int64
	if details.Collection != nil {
		collection = details.Collection.Name
		collectionID = details.Collection.ID
	}
	trailer := preferredTrailer(details.Videos.Results, language)
	writeJSON(w, 200, map[string]any{
		"title":            title,
		"original_title":   original,
		"overview":         details.Overview,
		"tagline":          details.Tagline,
		"runtime":          runtime,
		"genres":           genres,
		"studios":          studios,
		"backdrop_id":      registerArtwork(details.BackdropPath, "w780", session.ID, unlock[0]),
		"rating":           details.VoteAverage,
		"trailer_key":      trailer.Key,
		"trailer_language": trailer.Language,
		"can_request":      s.acquisitionAllowed(r.Context(), session, unlock[0], kind),
		"collection":       collection,
		"collection_id":    collectionID,
		"cast":             credits(details.Credits.Cast, 20, true),
		"crew":             credits(details.Credits.Crew, 30, false),
		"similar":          related(details.Similar),
		"recommendations":  related(details.Recommendations),
	})
}
