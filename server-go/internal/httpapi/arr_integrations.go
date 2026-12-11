package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

// Acquisition uses either operator environment settings or encrypted administrator configuration.
type arrConfig struct {
	service        string
	base           *url.URL
	key            string
	root           string
	quality        int
	username       string
	client         *http.Client
	enableRequests bool
	automatic      bool
	maxResolution  int
	languagePolicy downloadLanguagePolicy
	audioLanguage  int
}

var errArrConfig = errors.New("integration not configured")
var errArrResponse = errors.New("integration response unavailable")
var arrSlots = make(chan struct{}, 1)
var arrTrackingSlots = make(chan struct{}, 2)

func configuredArr(service string) (arrConfig, error) {
	var cfg arrConfig
	switch service {
	case "radarr", "sonarr", "prowlarr":
	default:
		return cfg, errArrConfig
	}
	prefix := "LARTHECA_" + strings.ToUpper(service) + "_"
	base, err := url.Parse(strings.TrimSpace(os.Getenv(prefix + "URL")))
	key := strings.TrimSpace(os.Getenv(prefix + "API_KEY"))
	if err != nil || base == nil || base.Hostname() == "" || base.User != nil ||
		base.RawQuery != "" || base.Fragment != "" || base.Opaque != "" || key == "" ||
		len(key) > 256 || strings.ContainsAny(key, "\r\n") {
		return cfg, errArrConfig
	}
	host := base.Hostname()
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	if base.Scheme != "https" && !(base.Scheme == "http" &&
		(loopback || os.Getenv("LARTHECA_ARR_ALLOW_HTTP") == "true")) {
		return cfg, errArrConfig
	}
	quality, _ := strconv.Atoi(os.Getenv(prefix + "QUALITY_PROFILE_ID"))
	cfg = arrConfig{service: service, base: base, key: key, root: strings.TrimSpace(os.Getenv(prefix + "ROOT_FOLDER")), quality: quality, enableRequests: os.Getenv("LARTHECA_ACQUISITIONS_ENABLED") == "true"}
	return cfg, nil
}

func (cfg arrConfig) canRequest() bool {
	return cfg.enableRequests &&
		(cfg.service == "radarr" || cfg.service == "sonarr") && (cfg.automatic || (cfg.root != "" && cfg.quality > 0))
}

func (cfg arrConfig) api(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	version := "/api/v3"
	if cfg.service == "prowlarr" {
		version = "/api/v1"
	}
	endpoint := *cfg.base
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + version + path
	endpoint.RawPath = ""
	endpoint.RawQuery = query.Encode()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil || len(raw) > 1<<20 {
			return errArrResponse
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return errArrResponse
	}
	req.Header.Set("X-Api-Key", cfg.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// providerHTTP refuses redirects, has bounded connections/timeouts and
	// does not send the API key to a URL provided by a client.
	client := cfg.client
	if client == nil {
		client = providerHTTP
	}
	resp, err := client.Do(req)
	if err != nil {
		return errArrResponse
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errArrResponse
	}
	const max = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil || len(raw) > max {
		return errArrResponse
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return errArrResponse
	}
	return nil
}

// Admin-only connection diagnostics; never return raw provider responses,
// filesystem paths, server URL or credentials to a device.
func (s *Server) arrStatus(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, "tmdb", time.Now()); err != nil {
		providerError(w, err)
		return
	}
	service := r.PathValue("service")
	if !knownIntegration(service) {
		writeProblem(w, 404, "Unknown integration", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	cfg, err := s.integrationConfig(r.Context(), session, unlock, service)
	if err != nil {
		if !integrationMissing(err) {
			writeProblem(w, 503, "Integration unavailable", "")
			return
		}
		writeJSON(w, 200, map[string]any{"configured": false, "connected": false, "can_request": false})
		return
	}
	select {
	case providerTestSlots <- struct{}{}:
		defer func() { <-providerTestSlots }()
	default:
		writeProblem(w, 429, "Connection test busy", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	stats, err := cfg.connectionStatus(ctx)
	connected := err == nil
	out := map[string]any{"configured": true, "connected": connected, "can_request": connected && cfg.canRequest()}
	for key, value := range stats {
		out[key] = value
	}
	writeJSON(w, 200, out)
}

func acquisitionService(kind string) string {
	switch kind {
	case "movie":
		return "radarr"
	case "series":
		return "sonarr"
	default:
		return ""
	}
}

// First version: an explicitly authorized administrator hands off a title to
// existing, operator-configured lawful acquisition sources. Ordinary users
// have no implicit right to cause a search or download.
func (s *Server) acquisitionAllowed(ctx context.Context, session store.DeviceSession, unlock, kind string) bool {
	cfg, err := s.integrationConfig(ctx, session, unlock, acquisitionService(kind))
	if err != nil || !cfg.canRequest() {
		return false
	}
	if !s.discoveryLibraryAvailable(ctx, session, unlock, kind) {
		return false
	}
	ready, err := s.store.ProviderCredentialStatus(ctx, session, unlock, "tmdb", time.Now())
	return err == nil && ready && s.vault != nil
}

type arrIdentity struct {
	ID         int64  `json:"id"`
	TMDB       int64  `json:"tmdbId"`
	TVDB       int64  `json:"tvdbId"`
	Title      string `json:"title"`
	HasFile    bool   `json:"hasFile"`
	Statistics struct {
		EpisodeFileCount int `json:"episodeFileCount"`
	} `json:"statistics"`
}

func (s *Server) acquisitionIdentity(ctx context.Context, session store.DeviceSession, unlock, kind string, id int64) (int64, error) {
	nonce, encrypted, err := s.store.DiscoveryCredential(ctx, session, unlock, time.Now())
	if err != nil || s.vault == nil {
		return 0, errArrResponse
	}
	plain, err := s.vault.Unseal("tmdb", nonce, encrypted)
	if err != nil {
		return 0, errArrResponse
	}
	defer clear(plain)
	req, err := providerCheckRequest(ctx, "tmdb", string(plain))
	if err != nil {
		return 0, errArrResponse
	}
	media := "movie"
	if kind == "series" {
		media = "tv"
	}
	req.URL.Path = "/3/" + media + "/" + strconv.FormatInt(id, 10)
	q := req.URL.Query()
	if kind == "series" {
		q.Set("append_to_response", "external_ids")
	}
	req.URL.RawQuery = q.Encode()
	resp, err := providerHTTP.Do(req)
	if err != nil {
		return 0, errArrResponse
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, errArrResponse
	}
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var details struct {
		ID       int64 `json:"id"`
		Adult    *bool `json:"adult"`
		External struct {
			TVDB int64 `json:"tvdb_id"`
		} `json:"external_ids"`
	}
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &details) != nil || details.ID != id ||
		details.Adult == nil || *details.Adult {
		return 0, errArrResponse
	}
	if kind == "series" {
		if details.External.TVDB <= 0 || details.External.TVDB > 2147483647 {
			return 0, errArrResponse
		}
		return details.External.TVDB, nil
	}
	return id, nil
}

func (s *Server) requestAcquisition(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	kind := r.PathValue("kind")
	id, err := strconv.ParseInt(r.PathValue("tmdbId"), 10, 64)
	if acquisitionService(kind) == "" || err != nil || id <= 0 || id > 2147483647 {
		writeProblem(w, 400, "Invalid media identity", "")
		return
	}
	if !s.acquisitionAllowed(r.Context(), session, unlock, kind) {
		writeProblem(w, 403, "Acquisition disabled or administrator authorization required", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		var in struct {
			Authorized bool `json:"authorized"`
		}
		if !decodeAccess(w, r, &in) {
			return
		}
		if !in.Authorized {
			writeProblem(w, 400, "Confirm authorized acquisition", "")
			return
		}
	}
	slots := arrSlots
	if r.Method == http.MethodGet {
		slots = arrTrackingSlots
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		writeProblem(w, 429, "Acquisition busy", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if kind == "movie" {
		if _, err := s.store.FindPlayableTMDBMovie(ctx, session, unlock, id, time.Now()); err == nil {
			writeJSON(w, 200, map[string]string{"status": "already_available"})
			return
		} else if !errors.Is(err, store.ErrLibraryNotFound) {
			writeProblem(w, 503, "Catalogue lookup unavailable", "")
			return
		}
	}
	external, err := s.acquisitionIdentity(ctx, session, unlock, kind, id)
	if err != nil {
		writeProblem(w, 422, "Provider identity unavailable", "")
		return
	}
	cfg, err := s.integrationConfig(ctx, session, unlock, acquisitionService(kind))
	if err != nil || !cfg.canRequest() {
		writeProblem(w, 503, "Acquisition configuration unavailable", "")
		return
	}
	resource, field, term := "movie", "tmdbId", "tmdb:"
	if kind == "series" {
		resource, field, term = "series", "tvdbId", "tvdb:"
	}
	// Check the existing collection before any mutation. A repeated request
	// never alters an existing record, quality profile, or monitoring policy.
	var existing []arrIdentity
	if err := cfg.api(ctx, http.MethodGet, "/"+resource, url.Values{field: {strconv.FormatInt(external, 10)}}, nil, &existing); err != nil {
		writeProblem(w, 503, "Acquisition service unavailable", "")
		return
	}
	matches := func(v arrIdentity) bool {
		if kind == "series" {
			return v.TVDB == external
		}
		return v.TMDB == external
	}
	for _, v := range existing {
		if matches(v) && v.ID > 0 {
			if r.Method == http.MethodGet {
				result := cfg.acquisitionTracking(ctx, v)
				if !s.acquisitionAllowed(ctx, session, unlock, kind) {
					writeProblem(w, 403, "Acquisition authorization changed", "")
					return
				}
				writeJSON(w, 200, result)
			} else {
				writeJSON(w, 200, map[string]string{"status": "already_managed", "service": cfg.service})
			}
			return
		}
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]string{"status": "not_managed", "service": cfg.service})
		return
	}
	var candidates []map[string]any
	if err := cfg.api(ctx, http.MethodGet, "/"+resource+"/lookup", url.Values{"term": {term + strconv.FormatInt(external, 10)}}, nil, &candidates); err != nil {
		writeProblem(w, 503, "Acquisition lookup unavailable", "")
		return
	}
	var selected map[string]any
	for _, v := range candidates {
		value, ok := v[field].(float64)
		if !ok || value != float64(external) {
			continue
		}
		if selected != nil {
			writeProblem(w, 422, "Ambiguous acquisition identity", "")
			return
		}
		selected = v
	}
	if selected == nil {
		writeProblem(w, 422, "Title not found by acquisition service", "")
		return
	}
	title, ok := selected["title"].(string)
	if !ok || strings.TrimSpace(title) == "" || len(title) > 2048 {
		writeProblem(w, 422, "Invalid acquisition identity", "")
		return
	}
	if cfg.automatic {
		libraries, err := s.store.ListManagedLibraries(ctx, session, unlock, time.Now())
		if err != nil {
			writeProblem(w, 403, "Library configuration unavailable", "")
			return
		}
		mediaType := "movies"
		if kind == "series" {
			mediaType = "series"
		}
		var paths []string
		for _, library := range libraries {
			if library.Enabled && !library.Restricted && library.MediaType == mediaType {
				paths = append(paths, library.Paths...)
			}
		}
		cfg.audioLanguage, err = s.acquisitionAudioLanguage(ctx, session, unlock, cfg.languagePolicy)
		if err != nil || cfg.audioLanguage == 0 {
			writeProblem(w, 503, "Preferred audio language unavailable", "")
			return
		}
		cfg, err = cfg.resolveAcquisitionDefaults(ctx, paths, s.mediaRoot, func() bool {
			return s.acquisitionAllowed(ctx, session, unlock, kind)
		})
		if err != nil {
			switch {
			case errors.Is(err, errAcquisitionRoot):
				writeProblem(w, 409, "Acquisition root mismatch", "")
			case errors.Is(err, errAcquisitionProfile):
				writeProblem(w, 409, "Acquisition profile unavailable", "")
			case errors.Is(err, errAcquisitionProfileCreation):
				writeProblem(w, 409, "Acquisition profile creation unconfirmed", "")
			case errors.Is(err, errAcquisitionAuthorization):
				writeProblem(w, 403, "Acquisition authorization changed", "")
			default:
				writeProblem(w, 503, "Acquisition configuration unavailable", "")
			}
			return
		}
	}
	// Explicit operator-defined destination/profile. Never trust a path or
	// profile returned by lookup, or overwrite an existing managed title.
	delete(selected, "id")
	delete(selected, "path")
	selected["rootFolderPath"] = cfg.root
	selected["qualityProfileId"] = cfg.quality
	selected["monitored"] = true
	if kind == "movie" {
		selected["minimumAvailability"] = "released"
		selected["addOptions"] = map[string]any{"searchForMovie": true}
	} else {
		selected["seasonFolder"] = true
		selected["addOptions"] = map[string]any{"monitor": "all", "searchForMissingEpisodes": true, "searchForCutoffUnmetEpisodes": false}
	}
	if !s.acquisitionAllowed(ctx, session, unlock, kind) {
		writeProblem(w, 403, "Acquisition authorization changed", "")
		return
	}
	var created arrIdentity
	if err := cfg.api(ctx, http.MethodPost, "/"+resource, nil, selected, &created); err != nil ||
		created.ID <= 0 || !matches(created) {
		// The remote mutation may already have succeeded. Do not retry
		// automatically; the next explicit request rechecks identity.
		writeProblem(w, 503, "Acquisition outcome unconfirmed; check integration before retrying", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, map[string]string{"status": "submitted", "service": cfg.service})
}
