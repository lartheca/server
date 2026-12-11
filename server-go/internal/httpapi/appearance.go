package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/store"
)

var appearanceEnums = map[string][]string{
	"default_language":     {"en", "fr", "de", "es", "it", "pt", "nl", "ja"},
	"visual_style":         {"cinema", "liquid_glass", "glassmorphism", "neumorphism", "flat", "material", "brutalist", "minimal", "retro", "editorial", "cyberpunk", "skeuomorphic"},
	"logo_alignment":       {"start", "center", "end"},
	"background_fit":       {"cover", "contain", "fill"},
	"background_alignment": {"center", "top", "bottom", "left", "right"},
	"theme_mode":           {"system", "light", "dark"},
	"font_family":          {"system", "sans", "serif", "rounded", "mono"},
	"font_weight":          {"regular", "medium", "bold"},
	"navigation":           {"top", "bottom", "left", "adaptive"},
	"navigation_mobile":    {"top", "bottom", "adaptive"},
	"navigation_tv":        {"top", "left", "adaptive"},
	"button_shape":         {"square", "rounded", "pill"},
	"button_style":         {"filled", "outlined", "tonal"},
	"button_size":          {"compact", "normal", "large"},
	"avatar_shape":         {"square", "rounded", "circle"},
	"avatar_size":          {"small", "medium", "large"},
	"home_layout":          {"cinema", "compact", "universes"},
	"hero_height":          {"small", "medium", "large"},
	"poster_shape":         {"square", "rounded"},
	"poster_density":       {"compact", "normal", "spacious"},
	"catalog_layout":       {"grid", "list"},
	"details_layout":       {"immersive", "compact"},
	"player_controls":      {"minimal", "standard", "extended"},
	"motion":               {"none", "subtle", "full"},
}

var appearanceColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

func appearanceText(value any, limit int, required bool) bool {
	s, ok := value.(string)
	return ok && utf8.RuneCountInString(s) <= limit &&
		(!required || strings.TrimSpace(s) != "") &&
		strings.IndexFunc(s, unicode.IsControl) == -1
}

func appearanceList(value any, allowed []string) bool {
	list, ok := value.([]any)
	if !ok || len(list) > len(allowed) {
		return false
	}
	seen := make(map[string]bool)
	for _, item := range list {
		s, ok := item.(string)
		if !ok || seen[s] || !slices.Contains(allowed, s) {
			return false
		}
		seen[s] = true
	}
	return true
}

// validateAppearance accepts only versioned declarative data. Asset existence
// is checked before publication.
func validateAppearance(doc map[string]any) (int64, bool) {
	version, ok := doc["schema_version"].(float64)
	if !ok || version != 1 || !appearanceText(doc["name"], 64, true) {
		return 0, false
	}
	revision, ok := doc["revision"].(float64)
	if !ok || revision < 0 || revision >= 9007199254740991 || math.Trunc(revision) != revision {
		return 0, false
	}
	for key, value := range doc {
		if allowed, exists := appearanceEnums[key]; exists {
			s, ok := value.(string)
			if !ok || !slices.Contains(allowed, s) {
				return 0, false
			}
			continue
		}
		switch key {
		case "schema_version", "revision", "name":
		case "tagline":
			if !appearanceText(value, 160, false) {
				return 0, false
			}
		case "welcome_message":
			if !appearanceText(value, 240, false) {
				return 0, false
			}
		case "logo_asset", "background_asset":
			if value != nil {
				s, ok := value.(string)
				if !ok || !appearanceAssetID.MatchString(s) {
					return 0, false
				}
			}
		case "primary", "secondary", "accent", "background", "surface", "text":
			s, ok := value.(string)
			if !ok || !appearanceColor.MatchString(s) {
				return 0, false
			}
		case "logo_width", "logo_height", "background_dimming":
			n, ok := value.(float64)
			if !ok {
				return 0, false
			}
			switch key {
			case "logo_width":
				if n < 32 || n > 160 {
					return 0, false
				}
			case "logo_height":
				if n < 20 || n > 56 {
					return 0, false
				}
			case "background_dimming":
				if n < 0.55 || n > 0.95 {
					return 0, false
				}
			}
		case "text_scale":
			n, ok := value.(float64)
			if !ok || n < 0.9 || n > 1.3 {
				return 0, false
			}
		case "show_service_name", "navigation_labels", "show_hero", "show_titles", "show_progress", "show_badges":
			if _, ok := value.(bool); !ok {
				return 0, false
			}
		case "universe_order":
			if !appearanceList(value, []string{"home", "movies", "series", "music", "books", "comics", "audiobooks"}) {
				return 0, false
			}
		case "home_sections":
			if !appearanceList(value, []string{"continue", "recent", "favorites", "recommendations", "collections", "universes"}) {
				return 0, false
			}
		default:
			return 0, false
		}
	}
	return int64(revision), true
}

func (s *Server) getAppearance(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentSession(w, r); !ok {
		return
	}
	document, err := s.store.Appearance(r.Context())
	if err != nil {
		writeProblem(w, 500, "Appearance lookup failed", "")
		return
	}
	writeJSON(w, 200, json.RawMessage(document))
}

func (s *Server) updateAppearance(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	var doc map[string]any
	if !decodeAccess(w, r, &doc) {
		return
	}
	revision, valid := validateAppearance(doc)
	if !valid {
		writeProblem(w, 400, "Invalid appearance configuration", "")
		return
	}
	for _, key := range []string{"logo_asset", "background_asset"} {
		if id, ok := doc[key].(string); ok {
			_, _, err := s.store.AppearanceAsset(r.Context(), id)
			if errors.Is(err, sql.ErrNoRows) {
				writeProblem(w, 400, "Unknown appearance asset", "")
				return
			}
			if err != nil {
				writeProblem(w, 500, "Appearance asset lookup failed", "")
				return
			}
		}
	}
	doc["revision"] = revision + 1
	document, err := json.Marshal(doc)
	if err != nil {
		writeProblem(w, 400, "Invalid appearance configuration", "")
		return
	}
	err = s.store.PublishAppearance(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), revision, string(document), time.Now())
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Appearance publication denied", "")
	case errors.Is(err, store.ErrAppearanceConflict):
		writeProblem(w, 409, "Appearance revision conflict", "")
	case err != nil:
		writeProblem(w, 500, "Appearance publication failed", "")
	default:
		writeJSON(w, 200, json.RawMessage(document))
	}
}
