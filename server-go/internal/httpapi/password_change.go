package httpapi

import (
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) changeOwnPassword(w http.ResponseWriter, r *http.Request) {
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
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if len(in.Current) == 0 || len(in.Current) > 1024 || len(in.New) > 1024 ||
		utf8.RuneCountInString(in.New) < 12 || in.Current == in.New {
		writeProblem(w, 400, "Invalid password format", "")
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	hash, err := s.store.OwnPasswordHash(r.Context(), session, unlock, time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Password change denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Password change unavailable", "")
		return
	}
	if !auth.VerifySecret(in.Current, hash) {
		writeProblem(w, 403, "Password change denied", "")
		return
	}
	next, err := auth.HashSecret(in.New)
	if err != nil {
		writeProblem(w, 500, "Password change unavailable", "")
		return
	}
	err = s.store.ChangeOwnPassword(r.Context(), session, unlock, hash, next, time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Password change denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Password change unavailable", "")
		return
	}
	w.WriteHeader(204)
}
