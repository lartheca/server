package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) currentSession(w http.ResponseWriter, r *http.Request) (store.DeviceSession, bool) {
	w.Header().Set("Cache-Control", "no-store")
	node, _ := DeviceID(r.Context())
	session, err := s.store.ResolveDeviceSession(r.Context(), node, bearer(r), time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 401, "Authentication failed", "")
		return session, false
	}
	if err != nil {
		writeProblem(w, 500, "Session lookup failed", "")
		return session, false
	}
	if err := s.store.RecordDeviceActivity(r.Context(), session, time.Now()); err != nil {
		s.log.Warn("device activity update failed")
	}
	return session, true
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	profiles, err := s.store.ListProfiles(r.Context(), session.UserID)
	if err != nil {
		writeProblem(w, 500, "Profile lookup failed", "")
		return
	}
	writeJSON(w, 200, profiles)
}

func (s *Server) unlockProfile(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		PIN string `json:"pin"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if in.PIN != "" && (len(in.PIN) < 4 || len(in.PIN) > 12) {
		writeProblem(w, 400, "Invalid PIN format", "")
		return
	}
	for _, c := range in.PIN {
		if c < '0' || c > '9' {
			writeProblem(w, 400, "Invalid PIN format", "")
			return
		}
	}
	profileID := r.PathValue("profileId")
	hash, err := s.store.ProfilePINHash(r.Context(), session.UserID, profileID)
	if errors.Is(err, sql.ErrNoRows) {
		writeProblem(w, 404, "Profile not found", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Profile lookup failed", "")
		return
	}
	if (hash == "" && in.PIN != "") || (hash != "" && !auth.VerifySecret(in.PIN, hash)) {
		writeProblem(w, 403, "Profile unlock denied", "")
		return
	}
	token, expires, err := s.store.IssueProfileUnlock(r.Context(), session, profileID, hash, time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Profile unlock denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Profile unlock failed", "")
		return
	}
	writeJSON(w, 200, map[string]any{"unlock_token": token, "expires_at": expires})
}

func (s *Server) updateProfileAvatar(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Avatar string `json:"avatar"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	switch in.Avatar {
	case "default", "cat", "dog", "rabbit", "bird", "robot", "fox", "bear", "owl", "panda", "astronaut", "dinosaur":
	default:
		writeProblem(w, 400, "Invalid avatar", "")
		return
	}
	err := s.store.UpdateProfileAvatar(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), r.PathValue("profileId"), in.Avatar, time.Now())
	switch {
	case errors.Is(err, store.ErrSessionDenied):
		writeProblem(w, 403, "Profile operation denied", "")
	case err != nil:
		writeProblem(w, 500, "Profile update failed", "")
	default:
		w.WriteHeader(204)
	}
}

func (s *Server) createSecondaryProfile(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		Name   string `json:"name"`
		Avatar string `json:"avatar"`
		PIN    string `json:"pin"`
		MaxAge *int   `json:"max_age"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Avatar == "" {
		in.Avatar = "default"
	}
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 ||
		strings.IndexFunc(in.Name, unicode.IsControl) >= 0 ||
		!store.ValidProfileAvatar(in.Avatar) ||
		(in.MaxAge != nil && (*in.MaxAge < 0 || *in.MaxAge > 21)) {
		writeProblem(w, 400, "Invalid profile settings", "")
		return
	}
	if in.PIN != "" && (len(in.PIN) < 4 || len(in.PIN) > 12) {
		writeProblem(w, 400, "Invalid PIN format", "")
		return
	}
	for _, c := range in.PIN {
		if c < '0' || c > '9' {
			writeProblem(w, 400, "Invalid PIN format", "")
			return
		}
	}
	var hash string
	if in.PIN != "" {
		var err error
		hash, err = auth.HashSecret(in.PIN)
		if err != nil {
			writeProblem(w, 500, "Profile creation failed", "")
			return
		}
	}
	profile, err := s.store.CreateSecondaryProfile(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), in.Name, in.Avatar, hash, in.MaxAge, time.Now())
	switch {
	case errors.Is(err, store.ErrSessionDenied):
		writeProblem(w, 403, "Profile operation denied", "")
	case errors.Is(err, store.ErrProfileLimit):
		writeProblem(w, 409, "Profile limit reached", "")
	case err != nil:
		writeProblem(w, 500, "Profile creation failed", "")
	default:
		writeJSON(w, 201, profile)
	}
}

func (s *Server) updateSecondaryProfile(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		Name   string          `json:"name"`
		Avatar string          `json:"avatar"`
		PIN    *string         `json:"pin"`
		MaxAge json.RawMessage `json:"max_age"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	var maxAge *int
	if len(in.MaxAge) == 0 || json.Unmarshal(in.MaxAge, &maxAge) != nil {
		writeProblem(w, 400, "Invalid age restriction", "")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 ||
		strings.IndexFunc(in.Name, unicode.IsControl) >= 0 ||
		!store.ValidProfileAvatar(in.Avatar) || (maxAge != nil && (*maxAge < 0 || *maxAge > 21)) {
		writeProblem(w, 400, "Invalid profile settings", "")
		return
	}
	var hash *string
	if in.PIN != nil {
		pin := *in.PIN
		if pin != "" && (len(pin) < 4 || len(pin) > 12) {
			writeProblem(w, 400, "Invalid PIN format", "")
			return
		}
		for _, c := range pin {
			if c < '0' || c > '9' {
				writeProblem(w, 400, "Invalid PIN format", "")
				return
			}
		}
		value := ""
		if pin != "" {
			var err error
			value, err = auth.HashSecret(pin)
			if err != nil {
				writeProblem(w, 500, "Profile update failed", "")
				return
			}
		}
		hash = &value
	}
	err := s.store.UpdateSecondaryProfile(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), r.PathValue("profileId"), in.Name, in.Avatar, hash, maxAge, time.Now())
	profileMutationResult(w, err)
}

func (s *Server) deleteSecondaryProfile(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	err := s.store.DeleteSecondaryProfile(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), r.PathValue("profileId"), time.Now())
	profileMutationResult(w, err)
}

func profileMutationResult(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrSessionDenied):
		writeProblem(w, 403, "Profile operation denied", "")
	case err != nil:
		writeProblem(w, 500, "Profile operation failed", "")
	default:
		w.WriteHeader(204)
	}
}

func (s *Server) profileLanguage(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	if r.Method == http.MethodGet {
		language, err := s.store.ProfileLanguage(r.Context(), session, unlock, time.Now())
		if err != nil {
			profileMutationResult(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"language": language})
		return
	}
	var in struct {
		Language *string `json:"language"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if in.Language == nil {
		writeProblem(w, 400, "Language required", "")
		return
	}
	switch *in.Language {
	case "", "en", "fr", "de", "es", "it", "pt", "nl", "ja":
	default:
		writeProblem(w, 400, "Unsupported language", "")
		return
	}
	profileMutationResult(w, s.store.SetProfileLanguage(r.Context(), session, unlock, *in.Language, time.Now()))
}

func (s *Server) profileUnlockStatus(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	if r.Method == http.MethodGet {
		_, err := s.store.ProfileLanguage(r.Context(), session, unlock, time.Now())
		profileMutationResult(w, err)
		return
	}
	expires, err := s.store.RenewProfileUnlock(r.Context(), session, unlock, time.Now())
	if err != nil {
		profileMutationResult(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"expires_at": expires})
}
