package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var downloadSizeReadSlots = make(chan struct{}, 2)
var errAcquisitionRoot = errors.New("acquisition root mismatch")
var errAcquisitionProfile = errors.New("acquisition profile unavailable")
var errAcquisitionProfileCreation = errors.New("acquisition profile creation unconfirmed")
var errAcquisitionAuthorization = errors.New("acquisition authorization changed")

type automaticQualityItem struct {
	ID      int  `json:"id"`
	Allowed bool `json:"allowed"`
	Quality *struct {
		ID         int    `json:"id"`
		Name       string `json:"name"`
		Resolution int    `json:"resolution"`
	} `json:"quality"`
	Items []automaticQualityItem `json:"items"`
}

type automaticQualityProfile struct {
	Language *struct {
		ID int `json:"id"`
	} `json:"language"`
	Name           string                   `json:"name"`
	MinFormatScore int                      `json:"minFormatScore"`
	FormatItems    []acquisitionFormatScore `json:"formatItems"`
	ID             int                      `json:"id"`
	Cutoff         int                      `json:"cutoff"`
	Upgrade        bool                     `json:"upgradeAllowed"`
	Items          []automaticQualityItem   `json:"items"`
}

// Score actual enabled qualities rather than assuming a profile name or ID.
func qualityScore(item automaticQualityItem) (int, bool) {
	if !item.Allowed {
		return 0, true
	}
	if item.Quality != nil {
		q := item.Quality
		if q.Resolution <= 0 {
			return 0, false
		}
		source := 0
		name := strings.ToLower(q.Name)
		switch {
		case strings.Contains(name, "remux"):
			source = 4
		case strings.Contains(name, "bluray"):
			source = 3
		case strings.Contains(name, "web"):
			source = 2
		}
		return q.Resolution*10 + source, true
	}
	best := 0
	for _, child := range item.Items {
		score, known := qualityScore(child)
		if !known {
			return 0, false
		}
		if score > best {
			best = score
		}
	}
	return best, true
}

func bestAcquisitionProfile(profiles []automaticQualityProfile, ceiling int) int {
	return bestLanguageAcquisitionProfile(profiles, ceiling, "", 0, nil, defaultDownloadLanguagePolicy())
}

func bestLanguageAcquisitionProfile(profiles []automaticQualityProfile, ceiling int, service string, language int, formats map[int]map[int]bool, policy downloadLanguagePolicy) int {
	bestID, bestRank := 0, int64(-1)
	for _, profile := range profiles {
		maximum, cutoff := 0, 0
		known := true
		for _, item := range profile.Items {
			score, ok := qualityScore(item)
			if !ok {
				known = false
			}
			if score > maximum {
				maximum = score
			}
			if item.ID == profile.Cutoff || (item.Quality != nil && item.Quality.ID == profile.Cutoff) {
				cutoff = score
			}
		}
		if profile.ID <= 0 || maximum == 0 || (ceiling > 0 && (!known || maximum/10 > ceiling)) {
			continue
		}
		rank := int64(maximum)*100000 + int64(cutoff)
		if profile.Upgrade {
			rank++
		}
		languageRank, required, compatible := languageProfileRank(profile, service, language, formats, policy)
		if !compatible || (policy.Required && !required) {
			continue
		}
		if policy.Priority == "language" {
			rank += int64(languageRank) * 1000000000000
		} else {
			rank = int64(maximum)*1000000 + int64(languageRank)*100000 + int64(cutoff)*2
			if profile.Upgrade {
				rank++
			}
		}
		if rank > bestRank || (rank == bestRank && profile.ID < bestID) {
			bestID, bestRank = profile.ID, rank
		}
	}
	return bestID
}

func normalizedArrPath(p string) string {
	return path.Clean(strings.ReplaceAll(p, "\\", "/"))
}

// The operator explicitly declares the provider's mount of the local media
// root. No suffix guessing, filesystem access or automatic Docker discovery.
func acquisitionLocalPath(remote, remoteRoot, localRoot string) string {
	if remote == "" || !path.IsAbs(remote) || strings.ContainsAny(remote, "\\\r\n\x00") {
		return ""
	}
	clean := path.Clean(remote)
	if clean != strings.TrimRight(remote, "/") && remote != "/" {
		return ""
	}
	if remoteRoot == "" {
		return clean
	}
	if !path.IsAbs(remoteRoot) || path.Clean(remoteRoot) != remoteRoot || remoteRoot == "/" ||
		strings.ContainsAny(remoteRoot, "\\\r\n\x00") || !filepath.IsAbs(localRoot) {
		return ""
	}
	if clean == remoteRoot {
		return filepath.Clean(localRoot)
	}
	if !strings.HasPrefix(clean, remoteRoot+"/") {
		return ""
	}
	return filepath.Join(localRoot, filepath.FromSlash(strings.TrimPrefix(clean, remoteRoot+"/")))
}

func configuredAcquisitionLocalPath(remote, localRoot string) string {
	return acquisitionLocalPath(remote, strings.TrimSpace(os.Getenv("LARTHECA_ARR_REMOTE_MEDIA_ROOT")), localRoot)
}

// Never send new acquisitions to a root outside the configured media
// libraries, even if it is the only provider root or a legacy saved root.
func matchingAcquisitionRoot(roots map[string]string, libraryPaths []string, savedRoot string) string {
	matches := map[string]string{}
	for _, candidate := range libraryPaths {
		normalized := normalizedArrPath(candidate)
		if value, ok := roots[normalized]; ok {
			matches[normalized] = value
		}
	}
	if savedRoot != "" {
		if value, ok := matches[normalizedArrPath(savedRoot)]; ok {
			return value
		}
	}
	if len(matches) == 1 {
		for _, value := range matches {
			return value
		}
	}
	return ""
}

func (cfg arrConfig) resolveAcquisitionDefaults(ctx context.Context, libraryPaths []string, localRoot string, authorize func() bool) (arrConfig, error) {
	var folders []struct {
		Path string `json:"path"`
	}
	var profiles []automaticQualityProfile
	if err := cfg.api(ctx, http.MethodGet, "/rootfolder", nil, nil, &folders); err != nil {
		return cfg, err
	}
	if err := cfg.api(ctx, http.MethodGet, "/qualityprofile", nil, nil, &profiles); err != nil {
		return cfg, err
	}
	roots := map[string]string{}
	for _, folder := range folders {
		if folder.Path != "" && len(folder.Path) <= 1024 && !strings.ContainsAny(folder.Path, "\r\n\x00") {
			if local := configuredAcquisitionLocalPath(folder.Path, localRoot); local != "" {
				roots[normalizedArrPath(local)] = folder.Path
			}
		}
	}
	root := matchingAcquisitionRoot(roots, libraryPaths, configuredAcquisitionLocalPath(cfg.root, localRoot))
	if root == "" {
		return cfg, errAcquisitionRoot
	}
	formats := cfg.acquisitionFormats(ctx)
	quality := bestLanguageAcquisitionProfile(profiles, cfg.maxResolution, cfg.service, cfg.audioLanguage, formats, cfg.languagePolicy)
	if quality <= 0 {
		var err error
		quality, err = cfg.createRequiredRadarrProfile(ctx, profiles, formats, authorize)
		if err != nil {
			return cfg, err
		}
	}
	cfg.root, cfg.quality = root, quality
	return cfg, nil
}

func (s *Server) downloadPolicy(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	service := r.PathValue("service")
	if service != "radarr" && service != "sonarr" && service != "whisparr" {
		writeProblem(w, 404, "Unknown download service", "")
		return
	}
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, integrationSecret(service), time.Now()); err != nil {
		providerError(w, err)
		return
	}
	if _, err := configuredArr(service); err == nil {
		writeProblem(w, 409, "Managed by server environment", "")
		return
	}
	if r.Method != http.MethodGet {
		select {
		case providerTestSlots <- struct{}{}:
			defer func() { <-providerTestSlots }()
		default:
			writeProblem(w, 429, "Integration busy", "")
			return
		}
	}
	in, err := s.storedIntegration(r.Context(), session, unlock, service)
	if err != nil {
		writeProblem(w, 404, "Connect the service first", "")
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"enabled": in.EnableRequests && service != "whisparr", "max_resolution": in.MaxResolution, "language_policy": in.downloadLanguages(), "requests_supported": service != "whisparr"})
		return
	}
	var policy struct {
		Enabled        *bool                   `json:"enabled"`
		MaxResolution  int                     `json:"max_resolution"`
		LanguagePolicy *downloadLanguagePolicy `json:"language_policy"`
	}
	if !decodeAccess(w, r, &policy) {
		return
	}
	if policy.Enabled == nil || (policy.MaxResolution != 0 && policy.MaxResolution != 2160 && policy.MaxResolution != 1080 && policy.MaxResolution != 720) {
		writeProblem(w, 400, "Invalid download policy", "")
		return
	}
	if service == "whisparr" && *policy.Enabled {
		writeProblem(w, 409, "Private requests are not enabled", "")
		return
	}
	if policy.LanguagePolicy != nil {
		if !policy.LanguagePolicy.valid() {
			writeProblem(w, 400, "Invalid download language policy", "")
			return
		}
		in.LanguagePolicy = policy.LanguagePolicy
	}
	in.EnableRequests, in.MaxResolution = *policy.Enabled, policy.MaxResolution
	plain, err := json.Marshal(in)
	if err != nil {
		writeProblem(w, 400, "Invalid download policy", "")
		return
	}
	defer clear(plain)
	nonce, encrypted, err := s.vault.Seal(integrationSecret(service), plain)
	if err != nil {
		writeProblem(w, 503, "Credential vault unavailable", "")
		return
	}
	if err := s.store.SaveProviderCredential(r.Context(), session, unlock, integrationSecret(service), nonce, encrypted, time.Now()); err != nil {
		providerError(w, err)
		return
	}
	w.WriteHeader(204)
}

// Size settings are provider-wide on Radarr and Sonarr v4. Do not silently
// update Sonarr v5 profiles or change unrelated quality definitions.
func (s *Server) downloadSizes(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	service := r.PathValue("service")
	if service != "radarr" && service != "sonarr" {
		writeProblem(w, 404, "Unknown download service", "")
		return
	}
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, integrationSecret(service), time.Now()); err != nil {
		providerError(w, err)
		return
	}
	cfg, err := s.integrationConfig(r.Context(), session, unlock, service)
	if err != nil {
		writeProblem(w, 404, "Connect the service first", "")
		return
	}
	slots := downloadSizeReadSlots
	if r.Method != http.MethodGet {
		if _, err := configuredArr(service); err == nil {
			writeProblem(w, 409, "Managed by server environment", "")
			return
		}
		slots = providerTestSlots
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		writeProblem(w, 429, "Integration busy", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if service == "sonarr" {
		var status struct {
			Version string `json:"version"`
		}
		if cfg.api(ctx, http.MethodGet, "/system/status", nil, nil, &status) != nil {
			writeProblem(w, 503, "Service unavailable", "")
			return
		}
		if !strings.HasPrefix(status.Version, "4.") && !strings.HasPrefix(status.Version, "3.") {
			writeProblem(w, 409, "Size settings are profile-specific on this Sonarr version", "")
			return
		}
	}
	if r.Method == http.MethodGet {
		var rows []struct {
			ID        int      `json:"id"`
			Title     string   `json:"title"`
			Min       *float64 `json:"minSize"`
			Max       *float64 `json:"maxSize"`
			Preferred *float64 `json:"preferredSize"`
		}
		if cfg.api(ctx, http.MethodGet, "/qualitydefinition", nil, nil, &rows) != nil {
			writeProblem(w, 503, "Size settings unavailable", "")
			return
		}
		writeJSON(w, 200, rows)
		return
	}
	var input struct {
		ID        int      `json:"id"`
		Min       *float64 `json:"min"`
		Max       *float64 `json:"max"`
		Preferred *float64 `json:"preferred"`
		Confirmed bool     `json:"confirmed"`
	}
	if !decodeAccess(w, r, &input) {
		return
	}
	if !input.Confirmed || input.ID <= 0 || input.Min == nil || *input.Min < 0 ||
		(input.Max != nil && (*input.Max <= 0 || *input.Max < *input.Min)) ||
		(input.Preferred != nil && (*input.Preferred < *input.Min || (input.Max != nil && *input.Preferred > *input.Max))) {
		writeProblem(w, 400, "Invalid size limits", "")
		return
	}
	endpoint := "/qualitydefinition/" + strconv.Itoa(input.ID)
	var existing map[string]any
	if cfg.api(ctx, http.MethodGet, endpoint, nil, nil, &existing) != nil || existing == nil || existing["id"] != float64(input.ID) {
		writeProblem(w, 503, "Quality definition unavailable", "")
		return
	}
	existing["minSize"], existing["maxSize"], existing["preferredSize"] = input.Min, input.Max, input.Preferred
	if _, err := s.store.ProviderCredentialStatus(ctx, session, unlock, integrationSecret(service), time.Now()); err != nil {
		providerError(w, err)
		return
	}
	if cfg.api(ctx, http.MethodPut, endpoint, nil, existing, nil) != nil {
		writeProblem(w, 503, "Size settings not confirmed by service", "")
		return
	}
	w.WriteHeader(204)
}
