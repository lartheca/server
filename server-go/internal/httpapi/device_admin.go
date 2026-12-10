package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) mainSession(w http.ResponseWriter, r *http.Request) (store.DeviceSession, bool) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return session, false
	}
	values := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(values) != 1 {
		writeProblem(w, 403, "Main profile unlock required", "")
		return session, false
	}
	err := s.store.ResolveMainUnlock(r.Context(), session, values[0], time.Now())
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 403, "Main profile unlock required", "")
		return session, false
	}
	if err != nil {
		writeProblem(w, 500, "Profile authorization failed", "")
		return session, false
	}
	return session, true
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	devices, err := s.store.ListManagedDevices(r.Context(), session.UserID, time.Now())
	if errors.Is(err, store.ErrDeviceDenied) {
		writeProblem(w, 403, "Device operation denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Device lookup failed", "")
		return
	}
	writeJSON(w, 200, devices)
}

func (s *Server) approveDevice(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	err := s.store.ApproveDevice(r.Context(), r.PathValue("deviceId"), session.UserID, time.Now())
	deviceMutationResult(w, err)
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	err := s.store.RevokeDevice(r.Context(), r.PathValue("deviceId"), session.UserID, time.Now())
	deviceMutationResult(w, err)
}

func deviceMutationResult(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrDeviceDenied) {
		writeProblem(w, 403, "Device operation denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Device operation failed", "")
		return
	}
	w.WriteHeader(204)
}
