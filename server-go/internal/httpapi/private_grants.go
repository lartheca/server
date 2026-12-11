package httpapi

import (
	"net/http"
	"time"
)

func (s *Server) privateAccountGrant(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	id := r.PathValue("accountId")
	if !accountCursor.MatchString(id) {
		writeProblem(w, 400, "Invalid account identifier", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPut {
		var in struct {
			Allowed *bool `json:"allowed"`
		}
		if !decodeAccess(w, r, &in) {
			return
		}
		if in.Allowed == nil {
			writeProblem(w, 400, "Access decision required", "")
			return
		}
		if err := s.store.SetPrivateAccount(r.Context(), session, unlock, id, *in.Allowed, time.Now()); err != nil {
			providerError(w, err)
			return
		}
	}
	allowed, err := s.store.PrivateAccountAllowed(r.Context(), session, unlock, id, time.Now())
	if err != nil {
		providerError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"allowed": allowed})
}

func (s *Server) privateAccess(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	access, err := s.store.PrivateAccess(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), time.Now())
	if err != nil {
		profileMutationResult(w, err)
		return
	}
	// Authorization is preparatory: no private catalogue or acquisition
	// endpoint is exposed by this capability.
	writeJSON(w, 200, access)
}

func (s *Server) privateProfileGrant(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	id := r.PathValue("profileId")
	if !accountCursor.MatchString(id) {
		writeProblem(w, 400, "Invalid profile identifier", "")
		return
	}
	var in struct {
		Allowed *bool `json:"allowed"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if in.Allowed == nil {
		writeProblem(w, 400, "Access decision required", "")
		return
	}
	err := s.store.SetPrivateProfile(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), id, *in.Allowed, time.Now())
	profileMutationResult(w, err)
}
