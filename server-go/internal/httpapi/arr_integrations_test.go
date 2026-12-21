package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestArrConfigurationRequiresOptIn(t *testing.T) {
	t.Setenv("LARTHECA_RADARR_URL", "http://127.0.0.1:7878")
	t.Setenv("LARTHECA_RADARR_API_KEY", "test-credential")
	t.Setenv("LARTHECA_RADARR_ROOT_FOLDER", "/media/films")
	t.Setenv("LARTHECA_RADARR_QUALITY_PROFILE_ID", "3")
	t.Setenv("LARTHECA_ACQUISITIONS_ENABLED", "false")
	cfg, err := configuredArr("radarr")
	if err != nil || cfg.canRequest() {
		t.Fatalf("disabled: %v", err)
	}
	t.Setenv("LARTHECA_ACQUISITIONS_ENABLED", "true")
	cfg, err = configuredArr("radarr")
	if err != nil || !cfg.canRequest() {
		t.Fatalf("explicit configuration: %v", err)
	}
	t.Setenv("LARTHECA_RADARR_QUALITY_PROFILE_ID", "0")
	cfg, err = configuredArr("radarr")
	if err != nil || cfg.canRequest() {
		t.Fatalf("missing quality profile: %v", err)
	}
	t.Setenv("LARTHECA_ARR_ALLOW_HTTP", "false")
	t.Setenv("LARTHECA_RADARR_URL", "http://example.test")
	if _, err := configuredArr("radarr"); err == nil {
		t.Fatal("unencrypted non-loopback origin accepted without opt-in")
	}
	t.Setenv("LARTHECA_RADARR_URL", "https://example.test/?api_key=bad")
	if _, err := configuredArr("radarr"); err == nil {
		t.Fatal("query-bearing origin accepted")
	}
}

func TestArrStatusUsesConfiguredPrefixAndHeader(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/arr/api/v1/system/status" ||
			r.Header.Get("X-Api-Key") != "test-credential" || r.URL.RawQuery != "" {
			t.Error("unexpected provider request")
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "2.0"})
	}))
	defer service.Close()
	t.Setenv("LARTHECA_PROWLARR_URL", service.URL+"/arr")
	t.Setenv("LARTHECA_PROWLARR_API_KEY", "test-credential")
	cfg, err := configuredArr("prowlarr")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := cfg.api(context.Background(), http.MethodGet, "/system/status", nil, nil, &out); err != nil || out["version"] != "2.0" {
		t.Fatalf("status: %v", err)
	}
}

func TestTrailerSelection(t *testing.T) {
	videos := []tmdbVideo{
		{Site: "YouTube", Type: "Teaser", Key: "aaaaaaaaaaa", Official: true, Language: "fr"},
		{Site: "YouTube", Type: "Trailer", Key: "bbbbbbbbbbb", Official: true, Language: "en"},
		{Site: "YouTube", Type: "Trailer", Key: "ccccccccccc", Official: true, Language: "fr"},
		{Site: "YouTube", Type: "Trailer", Key: "../invalid!", Official: true, Language: "fr"},
	}
	if got := selectTrailer(videos, "fr"); got != "ccccccccccc" {
		t.Fatalf("trailer key: %q", got)
	}
	if got := selectTrailer(videos[:1], "fr"); got != "" {
		t.Fatal("teaser selected instead of trailer")
	}
}

func TestTrailerPrefersRequestedLanguageOverOfficialFallback(t *testing.T) {
	videos := []tmdbVideo{
		{Site: "YouTube", Type: "Trailer", Key: "aaaaaaaaaaa", Official: true, Language: "en"},
		{Site: "YouTube", Type: "Trailer", Key: "bbbbbbbbbbb", Language: "fr"},
	}
	if got := preferredTrailer(videos, "fr"); got.Key != "bbbbbbbbbbb" || got.Language != "fr" {
		t.Fatalf("French preference ignored: %+v", got)
	}
	if got := preferredTrailer(videos, "ja"); got.Key != "aaaaaaaaaaa" || got.Language != "en" {
		t.Fatalf("English fallback not selected: %+v", got)
	}
}

func TestStoredAcquisitionRequiresExplicitConsentAndSettings(t *testing.T) {
	t.Setenv("LARTHECA_ACQUISITIONS_ENABLED", "false")
	in := integrationInput{URL: "http://127.0.0.1:7878", Credential: "test-key", Root: "/films", Quality: 1}
	cfg, err := in.config("radarr")
	if err != nil || cfg.canRequest() {
		t.Fatalf("requests must be disabled by default: %v", err)
	}
	in.EnableRequests = true
	cfg, err = in.config("radarr")
	if err != nil || !cfg.canRequest() {
		t.Fatalf("explicit consent with settings must enable requests: %v", err)
	}
	in.Root = ""
	if cfg, err := in.config("radarr"); err != nil || !cfg.canRequest() {
		t.Fatal("automatic root resolution should not block connection configuration")
	}
}

func TestAutomaticQualitySelection(t *testing.T) {
	var profiles []automaticQualityProfile
	raw := `[
		{"id":4,"cutoff":1,"items":[{"allowed":true,"quality":{"id":1,"name":"WEB-1080p","resolution":1080}}]},
		{"id":7,"cutoff":2,"items":[{"allowed":true,"quality":{"id":2,"name":"Remux-2160p","resolution":2160}}]}
	]`
	if err := json.Unmarshal([]byte(raw), &profiles); err != nil {
		t.Fatal(err)
	}
	if got := bestAcquisitionProfile(profiles, 0); got != 7 {
		t.Fatalf("maximum quality: %d", got)
	}
	if got := bestAcquisitionProfile(profiles, 1080); got != 4 {
		t.Fatalf("1080p ceiling: %d", got)
	}
	if got := bestAcquisitionProfile(profiles, 720); got != 0 {
		t.Fatalf("incompatible profile: %d", got)
	}
	if normalizedArrPath("/media/series/") != normalizedArrPath("/media/series") {
		t.Fatal("trailing separator changed path matching")
	}
}

func TestAcquisitionRootMustMatchLibrary(t *testing.T) {
	roots := map[string]string{"/downloads": "/downloads", "/media/films": "/media/films/"}
	if got := matchingAcquisitionRoot(roots, []string{"/media/films"}, "/downloads"); got != "/media/films/" {
		t.Fatalf("legacy wrong root selected: %q", got)
	}
	if got := matchingAcquisitionRoot(map[string]string{"/downloads": "/downloads"}, []string{"/media/films"}, ""); got != "" {
		t.Fatalf("unmatched sole root selected: %q", got)
	}
	if got := matchingAcquisitionRoot(roots, []string{"/downloads", "/media/films"}, ""); got != "" {
		t.Fatalf("ambiguous root selected: %q", got)
	}
	if got := matchingAcquisitionRoot(roots, []string{"/media/films/"}, "/media/films"); got != "/media/films/" {
		t.Fatalf("matching path rejected: %q", got)
	}
}

func TestAcquisitionRemoteMediaMapping(t *testing.T) {
	local := "/Users/test/Open Source/Lartheca/dev/media"
	for _, tc := range []struct {
		remote string
		want   string
	}{
		{"/media/movies/", local + "/movies"},
		{"/media/movies/Film/file.mkv", local + "/movies/Film/file.mkv"},
		{"/media", local},
		{"/media-other/movies", ""},
		{"/media/../other", ""},
		{"/media/movies/../series", ""},
		{"media/movies", ""},
	} {
		if got := acquisitionLocalPath(tc.remote, "/media", local); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.remote, got, tc.want)
		}
	}
	if got := acquisitionLocalPath("/media/movies", "", local); got != "/media/movies" {
		t.Fatal("unconfigured mapping changed native path")
	}
	roots := map[string]string{acquisitionLocalPath("/media/movies", "/media", local): "/media/movies"}
	if got := matchingAcquisitionRoot(roots, []string{local + "/movies"}, ""); got != "/media/movies" {
		t.Fatalf("mapped root rejected: %q", got)
	}
}
