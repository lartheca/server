package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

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
