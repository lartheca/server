package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

var accountCursor = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	after := r.URL.Query().Get("after")
	if after != "" && !accountCursor.MatchString(after) {
		writeProblem(w, 400, "Invalid account cursor", "")
		return
	}
	page, err := s.store.ListManagedAccounts(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), after, time.Now())
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Account directory access denied", "")
	case err != nil:
		writeProblem(w, 500, "Account directory lookup failed", "")
	default:
		writeJSON(w, 200, page)
	}
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Disabled *bool           `json:"disabled"`
		Approve  *bool           `json:"can_approve_devices"`
		Expires  json.RawMessage `json:"expires_at"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	var expiry *time.Time
	if in.Disabled == nil || in.Approve == nil || len(in.Expires) == 0 ||
		json.Unmarshal(in.Expires, &expiry) != nil || !accountCursor.MatchString(r.PathValue("accountId")) {
		writeProblem(w, 400, "Invalid account settings", "")
		return
	}
	err := s.store.UpdateManagedAccount(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), r.PathValue("accountId"), *in.Disabled, *in.Approve, expiry, time.Now())
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Account operation denied", "")
	case err != nil:
		writeProblem(w, 500, "Account operation failed", "")
	default:
		w.WriteHeader(204)
	}
}
