package httpapi

import (
	"encoding/json"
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
