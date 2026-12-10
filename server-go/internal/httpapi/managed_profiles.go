package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) listManagedProfiles(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	accountID := r.PathValue("accountId")
	if !accountCursor.MatchString(accountID) {
		writeProblem(w, 400, "Invalid account identifier", "")
		return
	}
	profiles, err := s.store.ListManagedProfiles(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), accountID, time.Now())
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Managed profile access denied", "")
	case err != nil:
		writeProblem(w, 500, "Managed profile lookup failed", "")
	default:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, profiles)
	}
}

func (s *Server) updateManagedProfileAge(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	accountID, profileID := r.PathValue("accountId"), r.PathValue("profileId")
	var in struct {
		MaxAge json.RawMessage `json:"max_age"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	var age *int
	if !accountCursor.MatchString(accountID) || !accountCursor.MatchString(profileID) ||
		len(in.MaxAge) == 0 || json.Unmarshal(in.MaxAge, &age) != nil ||
		(age != nil && (*age < 0 || *age > 21)) {
		writeProblem(w, 400, "Invalid profile restriction", "")
		return
	}
	err := s.store.UpdateManagedProfileAge(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), accountID, profileID, age, time.Now())
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Managed profile operation denied", "")
	case err != nil:
		writeProblem(w, 500, "Managed profile operation failed", "")
	default:
		w.WriteHeader(204)
	}
}
