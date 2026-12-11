package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

type downloadLanguagePolicy struct {
	Audio       string   `json:"audio"`
	PreferMulti bool     `json:"prefer_multi"`
	Required    bool     `json:"required"`
	Priority    string   `json:"priority"`
	Subtitles   []string `json:"subtitles"`
}

var acquisitionLanguageIDs = map[string]int{"en": 1, "fr": 2, "es": 3, "de": 4, "it": 5, "nl": 7, "ja": 8, "pt": 18}

func defaultDownloadLanguagePolicy() downloadLanguagePolicy {
	return downloadLanguagePolicy{Audio: "auto", PreferMulti: true, Priority: "resolution", Subtitles: []string{}}
}

func (p downloadLanguagePolicy) valid() bool {
	if p.Audio != "auto" && acquisitionLanguageIDs[p.Audio] == 0 {
		return false
	}
	if p.Priority != "language" && p.Priority != "resolution" {
		return false
	}
	seen := map[string]bool{}
	for _, code := range p.Subtitles {
		if acquisitionLanguageIDs[code] == 0 || seen[code] {
			return false
		}
		seen[code] = true
	}
	return len(p.Subtitles) <= len(acquisitionLanguageIDs)
}

func (in integrationInput) downloadLanguages() downloadLanguagePolicy {
	if in.LanguagePolicy == nil {
		return defaultDownloadLanguagePolicy()
	}
	p := *in.LanguagePolicy
	if p.Subtitles == nil {
		p.Subtitles = []string{}
	}
	return p
}

func (s *Server) acquisitionAudioLanguage(ctx context.Context, session store.DeviceSession, unlock string, policy downloadLanguagePolicy) (int, error) {
	if policy.Audio != "auto" {
		return acquisitionLanguageIDs[policy.Audio], nil
	}
	code, err := s.store.ProfileLanguage(ctx, session, unlock, time.Now())
	if err != nil {
		return 0, err
	}
	if code == "" {
		document, err := s.store.Appearance(ctx)
		if err != nil {
			return 0, err
		}
		var appearance struct {
			Language string `json:"default_language"`
		}
		if err := json.Unmarshal([]byte(document), &appearance); err != nil {
			return 0, err
		}
		code = appearance.Language
		if code == "" {
			code = "en"
		}
	}
	return acquisitionLanguageIDs[code], nil
}

type acquisitionFormatScore struct {
	Format int `json:"format"`
	Score  int `json:"score"`
}

type acquisitionCustomFormat struct {
	ID             int `json:"id"`
	Specifications []struct {
		Implementation string `json:"implementation"`
		Required       bool   `json:"required"`
		Negate         bool   `json:"negate"`
		Fields         []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"fields"`
	} `json:"specifications"`
}

// Only recognize explicit positive language conditions, not release names or
// custom-format names. Multiple language conditions must all be required.
func formatLanguages(f acquisitionCustomFormat) map[int]bool {
	out := map[int]bool{}
	count := 0
	for _, spec := range f.Specifications {
		if spec.Implementation == "LanguageSpecification" {
			count++
		}
	}
	for _, spec := range f.Specifications {
		if spec.Implementation != "LanguageSpecification" || spec.Negate || (count > 1 && !spec.Required) {
			continue
		}
		id := 0
		valid := true
		for _, field := range spec.Fields {
			switch field.Name {
			case "value":
				if json.Unmarshal(field.Value, &id) != nil {
					valid = false
				}
			case "exceptLanguage":
				var except bool
				if json.Unmarshal(field.Value, &except) != nil || except {
					valid = false
				}
			}
		}
		if valid && id > 0 {
			out[id] = true
		}
	}
	return out
}

func (cfg arrConfig) acquisitionFormats(ctx context.Context) map[int]map[int]bool {
	var rows []acquisitionCustomFormat
	if cfg.api(ctx, http.MethodGet, "/customformat", nil, nil, &rows) != nil {
		return nil
	}
	out := map[int]map[int]bool{}
	for _, row := range rows {
		if row.ID > 0 {
			out[row.ID] = formatLanguages(row)
		}
	}
	return out
}

// A profile can enforce a language natively (Radarr) or through a minimum
// format score greater than the sum of ALL positive scores not requiring it.
// This conservative bound never assumes that formats are mutually exclusive.
func languageProfileRank(profile automaticQualityProfile, service string, language int, formats map[int]map[int]bool, policy downloadLanguagePolicy) (int, bool, bool) {
	rank := 0
	required := false
	if service == "radarr" && profile.Language != nil {
		if profile.Language.ID == language && language > 0 {
			rank, required = 2, true
		} else if profile.Language.ID > 0 {
			// A different mandatory native language is not a suitable fallback
			// when this request requires the selected language. MULTI might
			// satisfy both, but we cannot infer that here.
			if policy.Required {
				return 0, false, false
			}
		}
	}
	var otherPositive int64
	positiveMatch, multi := false, false
	for _, item := range profile.FormatItems {
		if item.Score <= 0 {
			continue
		}
		langs := formats[item.Format]
		if language > 0 && langs[language] {
			positiveMatch = true
			if len(langs) > 1 {
				multi = true
			}
		} else {
			otherPositive += int64(item.Score)
		}
	}
	if positiveMatch {
		if rank < 2 {
			rank = 2
		}
		if int64(profile.MinFormatScore) > otherPositive {
			required = true
		}
	}
	if multi && policy.PreferMulti {
		rank++
	}
	return rank, required, true
}

// Create only a separate Radarr profile when an administrator requires a
// language and no compatible existing profile can be selected. Keep all
// source quality limits, format scores and upgrade rules. Never PUT or DELETE.
func (cfg arrConfig) createRequiredRadarrProfile(ctx context.Context, profiles []automaticQualityProfile, formats map[int]map[int]bool, authorize func() bool) (int, error) {
	if cfg.service != "radarr" || !cfg.languagePolicy.Required || cfg.audioLanguage <= 0 {
		return 0, errAcquisitionProfile
	}
	var candidates []automaticQualityProfile
	for _, p := range profiles {
		if p.Language != nil && !strings.HasPrefix(p.Name, "Lartheca - ") {
			candidates = append(candidates, p)
		}
	}
	baseID := bestAcquisitionProfile(candidates, cfg.maxResolution)
	if baseID <= 0 {
		return 0, errAcquisitionProfile
	}
	name := "Lartheca - Audio " + strconv.Itoa(cfg.audioLanguage) + " - Base " + strconv.Itoa(baseID)
	for _, p := range profiles {
		if p.Name == name {
			// A conflicting or edited profile is never overwritten.
			return 0, errAcquisitionProfile
		}
	}
	var body map[string]any
	if cfg.api(ctx, http.MethodGet, "/qualityprofile/"+strconv.Itoa(baseID), nil, nil, &body) != nil || body == nil || body["id"] != float64(baseID) {
		return 0, errArrResponse
	}
	if _, ok := body["language"].(map[string]any); !ok {
		return 0, errAcquisitionProfile
	}
	delete(body, "id")
	body["name"] = name
	body["language"] = map[string]any{"id": cfg.audioLanguage}
	if authorize == nil || !authorize() {
		return 0, errAcquisitionAuthorization
	}
	var created automaticQualityProfile
	if cfg.api(ctx, http.MethodPost, "/qualityprofile", nil, body, &created) != nil {
		return 0, errAcquisitionProfileCreation
	}
	if created.ID <= 0 || created.ID == baseID || created.Name != name ||
		bestLanguageAcquisitionProfile([]automaticQualityProfile{created}, cfg.maxResolution, cfg.service, cfg.audioLanguage, formats, cfg.languagePolicy) != created.ID {
		return 0, errAcquisitionProfileCreation
	}
	return created.ID, nil
}
