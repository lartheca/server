package httpapi

import (
    "encoding/json"
    "io"
    "net/http"
    "time"

    "github.com/lartheca/server/server-go/internal/store"
)

func readVideoProgress(w http.ResponseWriter, r *http.Request) (store.VideoProgress, bool) {
    var body struct {
        Position *int64 `json:"position"`
        Completed *bool `json:"completed"`
    }
    dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
    dec.DisallowUnknownFields()
    if err := dec.Decode(&body); err != nil || dec.Decode(new(any)) != io.EOF ||
        body.Position == nil || body.Completed == nil || *body.Position < 0 {
        writeProblem(w, 400, "Invalid progress", "")
        return store.VideoProgress{}, false
    }
    return store.VideoProgress{Position: *body.Position, Completed: *body.Completed}, true
}

func (s *Server) videoProgress(w http.ResponseWriter, r *http.Request) {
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
        progress, err := s.store.GetVideoProgress(r.Context(), session, unlock[0], item, time.Now())
        if err != nil {
            catalogError(w, err)
            return
        }
        writeJSON(w, 200, progress)
        return
    }
    progress, ok := readVideoProgress(w, r)
    if !ok {
        return
    }
    if err := s.store.PutVideoProgress(r.Context(), session, unlock[0], item, progress, time.Now()); err != nil {
        catalogError(w, err)
        return
    }
    w.WriteHeader(http.StatusNoContent)
}
