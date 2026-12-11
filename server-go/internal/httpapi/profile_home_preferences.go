package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) profileHomePreferences(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		p, err := s.store.GetHomePreferences(r.Context(), session, unlock[0], time.Now())
		if err != nil {
			catalogError(w, err)
			return
		}
		writeJSON(w, 200, p)
		return
	}
	var p store.HomePreferences
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || dec.Decode(new(any)) != io.EOF || !p.Valid() {
		writeProblem(w, 400, "Invalid home preferences", "")
		return
	}
	if err := s.store.SetHomePreferences(r.Context(), session, unlock[0], p, time.Now()); err != nil {
		catalogError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
