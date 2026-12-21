package httpapi

import (
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/auth"
)

func (s *Server) privateUnlock(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	var in struct {
		PIN   string `json:"pin"`
		Token string `json:"token"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	switch r.PathValue("action") {
	case "open":
		release := s.accessPermit(w, r)
		if release == nil {
			return
		}
		defer release()
		if len(in.PIN) < 4 || len(in.PIN) > 12 || in.Token != "" {
			writeProblem(w, 400, "Invalid PIN format", "")
			return
		}
		for _, c := range in.PIN {
			if c < '0' || c > '9' {
				writeProblem(w, 400, "Invalid PIN format", "")
				return
			}
		}
		hash, err := s.store.PrivatePINHash(r.Context(), session, unlock, time.Now())
		if err != nil || !auth.VerifySecret(in.PIN, hash) {
			writeProblem(w, 403, "Private unlock denied", "")
			return
		}
		token, expires, err := s.store.IssuePrivateUnlock(r.Context(), session, unlock, hash, time.Now())
		if err != nil {
			profileMutationResult(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"token": token, "expires_at": expires})
	case "status":
		profileMutationResult(w, s.store.ResolvePrivateUnlock(r.Context(), session, unlock, in.Token, time.Now()))
	case "lock":
		profileMutationResult(w, s.store.RevokePrivateUnlock(r.Context(), session, unlock, in.Token))
	default:
		writeProblem(w, 404, "Unsupported private operation", "")
	}
}
