package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAcquisitionLanguagePriority(t *testing.T) {
	var profiles []automaticQualityProfile
	raw := `[
		{"id":4,"language":{"id":2},"items":[{"allowed":true,"quality":{"id":1,"name":"WEB-1080p","resolution":1080}}]},
		{"id":7,"language":{"id":-1},"items":[{"allowed":true,"quality":{"id":2,"name":"Remux-2160p","resolution":2160}}]}
	]`
	if err := json.Unmarshal([]byte(raw), &profiles); err != nil {
		t.Fatal(err)
	}
	p := defaultDownloadLanguagePolicy()
	if got := bestLanguageAcquisitionProfile(profiles, 0, "radarr", 2, nil, p); got != 7 {
		t.Fatalf("resolution priority: %d", got)
	}
	p.Priority = "language"
	if got := bestLanguageAcquisitionProfile(profiles, 0, "radarr", 2, nil, p); got != 4 {
		t.Fatalf("language priority: %d", got)
	}
	p.Required = true
	if got := bestLanguageAcquisitionProfile(profiles, 0, "radarr", 2, nil, p); got != 4 {
		t.Fatalf("mandatory French: %d", got)
	}
	if got := bestLanguageAcquisitionProfile(profiles, 0, "sonarr", 2, nil, p); got != 0 {
		t.Fatalf("unverified Sonarr language accepted: %d", got)
	}
}

func TestAcquisitionLanguageCustomFormats(t *testing.T) {
	var f acquisitionCustomFormat
	if err := json.Unmarshal([]byte(`{"id":3,"specifications":[
		{"implementation":"LanguageSpecification","required":true,"fields":[{"name":"value","value":2},{"name":"exceptLanguage","value":false}]},
		{"implementation":"LanguageSpecification","required":true,"fields":[{"name":"value","value":1}]}
	]}`), &f); err != nil {
		t.Fatal(err)
	}
	langs := formatLanguages(f)
	if !langs[2] || !langs[1] {
		t.Fatal("explicit multilingual format not recognized")
	}
	p := defaultDownloadLanguagePolicy()
	profile := automaticQualityProfile{MinFormatScore: 100, FormatItems: []acquisitionFormatScore{{Format: 3, Score: 100}, {Format: 5, Score: 99}}}
	formats := map[int]map[int]bool{3: langs}
	if rank, required, _ := languageProfileRank(profile, "sonarr", 2, formats, p); rank != 3 || !required {
		t.Fatalf("expected enforced multilingual preference: %d %v", rank, required)
	}
	profile.FormatItems[1].Score = 100
	if _, required, _ := languageProfileRank(profile, "sonarr", 2, formats, p); required {
		t.Fatal("minimum format score can be satisfied without French")
	}
	p.PreferMulti = false
	if rank, _, _ := languageProfileRank(profile, "sonarr", 2, formats, p); rank != 2 {
		t.Fatalf("multilingual bonus not disabled: %d", rank)
	}
	f.Specifications[0].Required = false
	if formatLanguages(f)[2] {
		t.Fatal("optional language condition treated as guaranteed")
	}
}

func TestDownloadLanguagePolicyValidation(t *testing.T) {
	p := defaultDownloadLanguagePolicy()
	if !p.valid() {
		t.Fatal("invalid default policy")
	}
	p.Subtitles = []string{"fr", "en"}
	if !p.valid() {
		t.Fatal("valid subtitle preferences rejected")
	}
	p.Subtitles = []string{"fr", "fr"}
	if p.valid() {
		t.Fatal("duplicate subtitle language accepted")
	}
	p.Subtitles = nil
	p.Audio = "unknown"
	if p.valid() {
		t.Fatal("unknown audio language accepted")
	}
}

func TestDedicatedRadarrProfileDoesNotModifyBase(t *testing.T) {
	const base = `{"id":7,"name":"Ultra-HD","language":{"id":-1},"cutoff":2,"upgradeAllowed":true,"minFormatScore":0,"minUpgradeFormatScore":1,"formatItems":[],"items":[{"allowed":true,"quality":{"id":2,"name":"Bluray-2160p","resolution":2160}}]}`
	var profiles []automaticQualityProfile
	if err := json.Unmarshal([]byte("["+base+"]"), &profiles); err != nil {
		t.Fatal(err)
	}
	posts := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile/7":
			_, _ = w.Write([]byte(base))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/qualityprofile":
			posts++
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			lang, _ := body["language"].(map[string]any)
			if body["id"] != nil || lang["id"] != float64(2) || body["cutoff"] != float64(2) || body["upgradeAllowed"] != true {
				t.Errorf("incorrect clone: %+v", body)
			}
			body["id"] = 8
			_ = json.NewEncoder(w).Encode(body)
		default:
			t.Errorf("unexpected provider mutation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	cfg, err := (integrationInput{URL: upstream.URL, Credential: "test-key"}).config("radarr")
	if err != nil {
		t.Fatal(err)
	}
	cfg.languagePolicy.Required = true
	cfg.audioLanguage = 2
	if _, err := cfg.createRequiredRadarrProfile(context.Background(), profiles, nil, func() bool { return false }); err != errAcquisitionAuthorization || posts != 0 {
		t.Fatal("unauthorized profile creation")
	}
	if id, err := cfg.createRequiredRadarrProfile(context.Background(), profiles, nil, func() bool { return true }); err != nil || id != 8 || posts != 1 {
		t.Fatalf("profile creation: %d %v (%d posts)", id, err, posts)
	}
}
