package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) listOwnSessions(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	items, err := s.store.ListOwnSessions(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Session management denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Session lookup failed", "")
		return
	}
	writeJSON(w, 200, map[string]any{"sessions": items})
}

func (s *Server) revokeOwnSession(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	target := r.PathValue("sessionId")
	if len(target) != 36 {
		writeProblem(w, 403, "Session management denied", "")
		return
	}
	err := s.store.RevokeOwnSession(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), target, time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Session management denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Session revocation failed", "")
		return
	}
	w.WriteHeader(204)
}
