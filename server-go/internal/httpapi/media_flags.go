package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) mediaFlags(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	item := r.PathValue("itemId")
	if !accountCursor.MatchString(item) {
		writeProblem(w, 400, "Invalid catalogue identifier", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		flags, err := s.store.GetMediaFlags(r.Context(), session, unlock[0], item, time.Now())
		if err != nil {
			catalogError(w, err)
			return
		}
		writeJSON(w, 200, flags)
		return
	}
	var body struct {
		Favorite  *bool `json:"favorite"`
		Watchlist *bool `json:"watchlist"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.Decode(new(any)) != io.EOF || body.Favorite == nil || body.Watchlist == nil {
		writeProblem(w, 400, "Invalid media flags", "")
		return
	}
	if err := s.store.PutMediaFlags(r.Context(), session, unlock[0], item, store.MediaFlags{Favorite: *body.Favorite, Watchlist: *body.Watchlist}, time.Now()); err != nil {
		catalogError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
