package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var providerTestSlots = make(chan struct{}, 2)

var providerHTTP = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		MaxIdleConns:        4,
		MaxConnsPerHost:     2,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	},
}

func providerCheckRequest(ctx context.Context, provider, credential string) (*http.Request, error) {
	var endpoint string
	switch provider {
	case "tmdb":
		endpoint = "https://api.themoviedb.org/3/authentication"
	case "fanart":
		endpoint = "https://webservice.fanart.tv/v3/movies/550"
	case "stashdb":
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://stashdb.org/graphql", strings.NewReader(`{"query":"query { version { __typename } }"}`))
		if err != nil {
			return nil, err
		}
		req.Header.Set("ApiKey", credential)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	default:
		return nil, errors.New("unknown provider")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Lartheca/1.0")
	if provider == "tmdb" {
		if len(credential) == 32 && strings.IndexFunc(credential, func(r rune) bool {
			return !strings.ContainsRune("0123456789abcdefABCDEF", r)
		}) == -1 {
			req.URL.RawQuery = url.Values{"api_key": {credential}}.Encode()
		} else {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
	} else {
		req.Header.Set("api-key", credential)
	}
	return req, nil
}

func providerCheckStatus(code int) string {
	switch code {
	case 200:
		return "valid"
	case 401, 403:
		return "invalid"
	case 429:
		return "rate_limited"
	default:
		return "unavailable"
	}
}

func (s *Server) testProviderCredential(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	provider := r.PathValue("providerId")
	if provider != "tmdb" && provider != "fanart" && provider != "stashdb" {
		writeProblem(w, 404, "Unknown provider", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	configured, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, provider, time.Now())
	if err != nil {
		providerError(w, err)
		return
	}
	result := func(status string) {
		writeJSON(w, 200, map[string]string{"status": status})
	}
	if !configured {
		result("not_configured")
		return
	}
	select {
	case providerTestSlots <- struct{}{}:
		defer func() { <-providerTestSlots }()
	default:
		writeProblem(w, 429, "Too many provider tests", "")
		return
	}
	nonce, encrypted, err := s.store.ReadProviderCredential(r.Context(), session, unlock, provider, time.Now())
	if errors.Is(err, sql.ErrNoRows) {
		writeProblem(w, 403, "Credential or authorization changed", "")
		return
	}
	if err != nil || s.vault == nil {
		result("unavailable")
		return
	}
	plain, err := s.vault.Unseal(provider, nonce, encrypted)
	if err != nil {
		result("unavailable")
		return
	}
	defer clear(plain)
	req, err := providerCheckRequest(r.Context(), provider, string(plain))
	if err != nil {
		result("unavailable")
		return
	}
	response, err := providerHTTP.Do(req)
	if err != nil {
		// Network errors may include request URLs containing credentials.
		result("unavailable")
		return
	}
	defer response.Body.Close()
	if provider == "stashdb" && response.StatusCode == http.StatusOK {
		var payload struct {
			Data struct {
				Version *struct {
					Type string `json:"__typename"`
				} `json:"version"`
			} `json:"data"`
			Errors []json.RawMessage `json:"errors"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(&payload); err != nil {
			result("unavailable")
		} else if len(payload.Errors) != 0 || payload.Data.Version == nil || payload.Data.Version.Type != "Version" {
			result("invalid")
		} else {
			result("valid")
		}
		return
	}
	result(providerCheckStatus(response.StatusCode))
}
