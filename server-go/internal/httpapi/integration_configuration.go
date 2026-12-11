package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

type integrationInput struct {
	URL            string                  `json:"url"`
	Credential     string                  `json:"credential"`
	Username       string                  `json:"username,omitempty"`
	Root           string                  `json:"root_folder,omitempty"`
	Quality        int                     `json:"quality_profile_id,omitempty"`
	AllowHTTP      bool                    `json:"allow_private_http"`
	EnableRequests bool                    `json:"enable_requests"`
	MaxResolution  int                     `json:"max_resolution,omitempty"`
	LanguagePolicy *downloadLanguagePolicy `json:"language_policy,omitempty"`
}

func knownIntegration(service string) bool {
	switch service {
	case "prowlarr", "sonarr", "radarr", "qbittorrent", "whisparr":
		return true
	}
	return false
}

// Only the unlocked main administrator can choose an endpoint. Resolve and
// filter every actual dial; do not follow redirects or use ambient proxies.
func integrationDial(privateOnly bool) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errArrConfig
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, errArrResponse
		}
		dialer := net.Dialer{Timeout: 3 * time.Second}
		for _, raw := range ips {
			ip := raw.Unmap()
			if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.Zone() != "" {
				continue
			}
			private := ip.IsPrivate() || ip.IsLoopback()
			if privateOnly && !private {
				continue
			}
			if !private && !ip.IsGlobalUnicast() {
				continue
			}
			// Block carrier-grade NAT space, including platform metadata addresses.
			if netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
				continue
			}
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errArrResponse
	}
}

func integrationHTTP(privateOnly bool) *http.Client {
	return &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:           integrationDial(privateOnly),
			DisableKeepAlives:     true,
			TLSHandshakeTimeout:   4 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
		},
	}
}

func (in integrationInput) config(service string) (arrConfig, error) {
	base, err := url.Parse(in.URL)
	if !knownIntegration(service) || err != nil || base == nil || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || base.Opaque != "" ||
		len(in.URL) > 1024 || len(in.Credential) == 0 || len(in.Credential) > 1024 ||
		len(in.Username) > 128 || len(in.Root) > 1024 || in.Quality < 0 ||
		strings.ContainsAny(in.Credential+in.Username+in.URL+in.Root, "\r\n\x00") {
		return arrConfig{}, errArrConfig
	}
	if base.Scheme != "https" && base.Scheme != "http" {
		return arrConfig{}, errArrConfig
	}
	host := base.Hostname()
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	if base.Scheme == "http" && !loopback && !in.AllowHTTP {
		return arrConfig{}, errArrConfig
	}
	if service == "qbittorrent" && strings.TrimSpace(in.Username) == "" {
		return arrConfig{}, errArrConfig
	}
	if service != "qbittorrent" && (len(in.Credential) > 256 || strings.TrimSpace(in.Credential) != in.Credential) {
		return arrConfig{}, errArrConfig
	}
	if in.EnableRequests && service != "radarr" && service != "sonarr" {
		return arrConfig{}, errArrConfig
	}
	return arrConfig{service: service, base: base, key: in.Credential, root: in.Root, quality: in.Quality,
		username: in.Username, client: integrationHTTP(base.Scheme == "http"), enableRequests: in.EnableRequests, automatic: true, maxResolution: in.MaxResolution, languagePolicy: in.downloadLanguages()}, nil
}

func integrationSecret(service string) string { return "integration:" + service }

func (s *Server) storedIntegration(ctx context.Context, session store.DeviceSession, unlock, service string) (integrationInput, error) {
	var in integrationInput
	if s.vault == nil {
		return in, errArrConfig
	}
	nonce, encrypted, err := s.store.ReadProviderCredential(ctx, session, unlock, integrationSecret(service), time.Now())
	if err != nil {
		return in, err
	}
	plain, err := s.vault.Unseal(integrationSecret(service), nonce, encrypted)
	if err != nil {
		return in, err
	}
	defer clear(plain)
	if json.Unmarshal(plain, &in) != nil {
		return in, errArrConfig
	}
	return in, nil
}

// Preserve explicitly supplied environment settings as the operator override.
func (s *Server) integrationConfig(ctx context.Context, session store.DeviceSession, unlock, service string) (arrConfig, error) {
	if cfg, err := configuredArr(service); err == nil {
		return cfg, nil
	}
	in, err := s.storedIntegration(ctx, session, unlock, service)
	if err != nil {
		return arrConfig{}, err
	}
	return in.config(service)
}

func (s *Server) integrationConfiguration(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	service := r.PathValue("service")
	if !knownIntegration(service) {
		writeProblem(w, 404, "Unknown integration", "")
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		select {
		case providerTestSlots <- struct{}{}:
			defer func() { <-providerTestSlots }()
		default:
			writeProblem(w, 429, "Connection test busy", "")
			return
		}
	}
	configured, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, integrationSecret(service), time.Now())
	if err != nil {
		providerError(w, err)
		return
	}
	_, envErr := configuredArr(service)
	managed := envErr == nil
	if r.Method == http.MethodGet {
		out := map[string]any{"configured": configured || managed, "managed_by_environment": managed}
		if configured && !managed {
			in, err := s.storedIntegration(r.Context(), session, unlock, service)
			if err != nil {
				writeProblem(w, 503, "Integration vault unavailable", "")
				return
			}
			out["url"], out["username"], out["root_folder"], out["quality_profile_id"], out["allow_private_http"] = in.URL, in.Username, in.Root, in.Quality, in.AllowHTTP
			out["enable_requests"] = in.EnableRequests
		}
		writeJSON(w, 200, out)
		return
	}
	if managed {
		writeProblem(w, 409, "Integration managed by server environment", "")
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.store.DeleteProviderCredential(r.Context(), session, unlock, integrationSecret(service), time.Now()); err != nil {
			providerError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	if s.vault == nil {
		writeProblem(w, 503, "Credential vault unavailable", "")
		return
	}
	var in integrationInput
	if !decodeAccess(w, r, &in) {
		return
	}
	if configured {
		saved, err := s.storedIntegration(r.Context(), session, unlock, service)
		if err != nil {
			writeProblem(w, 503, "Integration vault unavailable", "")
			return
		}
		sameOrigin := saved.URL == in.URL && saved.Username == in.Username
		if in.Credential == "" {
			if !sameOrigin {
				writeProblem(w, 400, "Re-enter the credential when changing the connection", "")
				return
			}
			in.Credential = saved.Credential
		}
		// Connection editing never changes download policy; changing the
		// destination requires explicit reauthorization in Downloads.
		in.EnableRequests = sameOrigin && saved.EnableRequests
		in.MaxResolution = saved.MaxResolution
		in.LanguagePolicy = saved.LanguagePolicy
		if sameOrigin {
			in.Root, in.Quality = saved.Root, saved.Quality
		} else {
			in.Root, in.Quality = "", 0
		}
	} else {
		in.EnableRequests, in.Root, in.Quality, in.MaxResolution = false, "", 0, 0
		in.LanguagePolicy = nil
	}
	cfg, err := in.config(service)
	if err != nil {
		writeProblem(w, 400, "Invalid integration configuration", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if _, err := cfg.connectionStatus(ctx); err != nil {
		writeProblem(w, 503, "Integration connection failed", "")
		return
	}
	if r.Method == http.MethodPost {
		w.WriteHeader(204)
		return
	}
	plain, err := json.Marshal(in)
	if err != nil {
		writeProblem(w, 400, "Invalid integration configuration", "")
		return
	}
	defer clear(plain)
	nonce, encrypted, err := s.vault.Seal(integrationSecret(service), plain)
	if err != nil {
		writeProblem(w, 400, "Integration configuration too large", "")
		return
	}
	if err := s.store.SaveProviderCredential(r.Context(), session, unlock, integrationSecret(service), nonce, encrypted, time.Now()); err != nil {
		providerError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (cfg arrConfig) connectionStatus(ctx context.Context) (map[string]any, error) {
	if cfg.service == "qbittorrent" {
		return cfg.qbitStatus(ctx)
	}
	var status struct {
		Version string `json:"version"`
	}
	if err := cfg.api(ctx, http.MethodGet, "/system/status", nil, nil, &status); err != nil || status.Version == "" || len(status.Version) > 80 {
		return nil, errArrResponse
	}
	return nil, nil
}

// qBittorrent Web API v2: use a short-lived cookie obtained from the configured
// origin, never return upstream data or credentials to a device.
func (cfg arrConfig) qbitStatus(ctx context.Context) (map[string]any, error) {
	client := cfg.client
	if client == nil {
		client = providerHTTP
	}
	origin := cfg.base.Scheme + "://" + cfg.base.Host
	request := func(method, path string, form url.Values, cookies []*http.Cookie) (*http.Response, error) {
		endpoint := *cfg.base
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/api/v2" + path
		endpoint.RawPath = ""
		if path == "/torrents/info" {
			endpoint.RawQuery = "filter=downloading"
		}
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
		if err != nil {
			return nil, errArrResponse
		}
		req.Header.Set("Referer", origin)
		req.Header.Set("Origin", origin)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errArrResponse
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return nil, errArrResponse
		}
		return resp, nil
	}
	login, err := request(http.MethodPost, "/auth/login", url.Values{"username": {cfg.username}, "password": {cfg.key}}, nil)
	if err != nil {
		return nil, err
	}
	cookies := login.Cookies()
	raw, err := io.ReadAll(io.LimitReader(login.Body, 128))
	login.Body.Close()
	if err != nil || len(cookies) == 0 || (login.StatusCode != 204 && strings.TrimSpace(string(raw)) != "Ok.") {
		return nil, errArrResponse
	}
	defer func() {
		if resp, err := request(http.MethodPost, "/auth/logout", url.Values{}, cookies); err == nil {
			resp.Body.Close()
		}
	}()
	version, err := request(http.MethodGet, "/app/version", nil, cookies)
	if err != nil {
		return nil, err
	}
	v, err := io.ReadAll(io.LimitReader(version.Body, 128))
	version.Body.Close()
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(v)), "v") {
		return nil, errArrResponse
	}
	result := map[string]any{}
	transfer, err := request(http.MethodGet, "/transfer/info", nil, cookies)
	if err == nil {
		var data struct {
			Download int64 `json:"dl_info_speed"`
			Upload   int64 `json:"up_info_speed"`
		}
		if json.NewDecoder(io.LimitReader(transfer.Body, 1<<20)).Decode(&data) == nil && data.Download >= 0 && data.Upload >= 0 {
			result["download_speed"], result["upload_speed"] = data.Download, data.Upload
		}
		transfer.Body.Close()
	}
	// Only aggregate active-download metrics, never torrent names, paths,
	// trackers or hashes. qBittorrent reports 8640000 for an unknown ETA.
	queue, err := request(http.MethodGet, "/torrents/info", nil, cookies)
	if err == nil {
		var rows []struct {
			Size     int64   `json:"size"`
			Progress float64 `json:"progress"`
			ETA      int64   `json:"eta"`
		}
		raw, readErr := io.ReadAll(io.LimitReader(queue.Body, (8<<20)+1))
		queue.Body.Close()
		if readErr == nil && len(raw) <= 8<<20 && json.Unmarshal(raw, &rows) == nil && rows != nil {
			var total, done float64
			var eta int64
			knownETA := len(rows) > 0
			for _, row := range rows {
				if row.Size > 0 && row.Progress >= 0 && row.Progress <= 1 {
					total += float64(row.Size)
					done += float64(row.Size) * row.Progress
				}
				if row.ETA < 0 || row.ETA >= 8640000 {
					knownETA = false
				}
				if row.ETA > eta {
					eta = row.ETA
				}
			}
			result["active_downloads"] = len(rows)
			if total > 0 {
				result["download_progress"] = done / total
			}
			if knownETA {
				result["eta_seconds"] = eta
			}
		}
	}
	return result, nil
}

// A missing encrypted record is an ordinary unconfigured state.
func integrationMissing(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, errArrConfig)
}

type acquisitionQuality struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type acquisitionOptions struct {
	RootFolders     []string             `json:"root_folders"`
	QualityProfiles []acquisitionQuality `json:"quality_profiles"`
}

func (cfg arrConfig) acquisitionOptions(ctx context.Context) (acquisitionOptions, error) {
	out := acquisitionOptions{RootFolders: []string{}, QualityProfiles: []acquisitionQuality{}}
	var folders []struct {
		Path string `json:"path"`
	}
	var profiles []acquisitionQuality
	if cfg.service != "radarr" && cfg.service != "sonarr" {
		return out, errArrConfig
	}
	if err := cfg.api(ctx, http.MethodGet, "/rootfolder", nil, nil, &folders); err != nil {
		return out, err
	}
	if err := cfg.api(ctx, http.MethodGet, "/qualityprofile", nil, nil, &profiles); err != nil {
		return out, err
	}
	for _, folder := range folders {
		if folder.Path != "" && len(folder.Path) <= 1024 && !strings.ContainsAny(folder.Path, "\r\n\x00") {
			out.RootFolders = append(out.RootFolders, folder.Path)
		}
	}
	for _, profile := range profiles {
		if profile.ID > 0 && profile.Name != "" && len(profile.Name) <= 256 {
			out.QualityProfiles = append(out.QualityProfiles, profile)
		}
	}
	return out, nil
}

func (o acquisitionOptions) contains(root string, quality int) bool {
	foundRoot, foundQuality := false, false
	for _, folder := range o.RootFolders {
		foundRoot = foundRoot || root == folder
	}
	for _, profile := range o.QualityProfiles {
		foundQuality = foundQuality || quality == profile.ID
	}
	return foundRoot && foundQuality
}

func (s *Server) integrationOptions(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	service := r.PathValue("service")
	if service != "radarr" && service != "sonarr" {
		writeProblem(w, 404, "Unknown acquisition integration", "")
		return
	}
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, "tmdb", time.Now()); err != nil {
		providerError(w, err)
		return
	}
	cfg, err := s.integrationConfig(r.Context(), session, unlock, service)
	if err != nil {
		writeProblem(w, 503, "Integration unavailable", "")
		return
	}
	select {
	case providerTestSlots <- struct{}{}:
		defer func() { <-providerTestSlots }()
	default:
		writeProblem(w, 429, "Connection test busy", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	options, err := cfg.acquisitionOptions(ctx)
	if err != nil {
		writeProblem(w, 503, "Acquisition choices unavailable", "")
		return
	}
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, "tmdb", time.Now()); err != nil {
		providerError(w, err)
		return
	}
	writeJSON(w, 200, options)
}
