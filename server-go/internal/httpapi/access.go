package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/store"
)

func decodeAccess(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil || dec.Decode(new(any)) != io.EOF {
		writeProblem(w, 400, "Invalid request", "")
		return false
	}
	return true
}

func (s *Server) accessPermit(w http.ResponseWriter, r *http.Request) func() {
	node, _ := DeviceID(r.Context())
	release := s.limiter.Acquire(node, time.Now())
	if release == nil {
		w.Header().Set("Retry-After", "1")
		writeProblem(w, 429, "Too many requests", "")
	}
	return release
}

func (s *Server) requestDevice(w http.ResponseWriter, r *http.Request) {
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		Name     string `json:"name"`
		Platform string `json:"platform"`
		Email    string `json:"account_email"`
		Shared   bool   `json:"shared"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 128 || strings.TrimSpace(in.Platform) == "" || len(in.Platform) > 64 || len(in.Email) > 254 {
		writeProblem(w, 400, "Invalid device request", "")
		return
	}
	node, _ := DeviceID(r.Context())
	d, err := s.store.RequestDeviceWithHint(r.Context(), node, in.Name, in.Platform, in.Email, in.Shared)
	if err != nil {
		writeProblem(w, 500, "Device request failed", "")
		return
	}
	writeJSON(w, 200, map[string]string{"status": d.Status})
}

func (s *Server) deviceStatus(w http.ResponseWriter, r *http.Request) {
	node, _ := DeviceID(r.Context())
	d, err := s.store.DeviceByNodeID(r.Context(), node)
	if errors.Is(err, sql.ErrNoRows) {
		writeProblem(w, 404, "Device not found", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Device lookup failed", "")
		return
	}
	writeJSON(w, 200, map[string]string{"status": d.Status})
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Email) == "" || len(in.Email) > 254 || len(in.Password) == 0 || len(in.Password) > 1024 {
		writeProblem(w, 400, "Invalid credentials format", "")
		return
	}
	node, _ := DeviceID(r.Context())
	now := time.Now()
	userID, hash, err := s.store.LoginCredential(r.Context(), node, in.Email, now)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeProblem(w, 500, "Authentication unavailable", "")
		return
	}
	if err != nil {
		hash = s.dummyHash
	}
	valid := auth.VerifySecret(in.Password, hash)
	if err != nil || !valid {
		writeProblem(w, 401, "Authentication failed", "")
		return
	}
	session, token, err := s.store.IssueDeviceSession(r.Context(), node, userID, time.Now(), time.Now().Add(30*24*time.Hour))
	if errors.Is(err, store.ErrSessionDenied) {
		writeProblem(w, 401, "Authentication failed", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Session creation failed", "")
		return
	}
	writeJSON(w, 201, map[string]any{"session_token": token, "expires_at": session.ExpiresAt})
}

func bearer(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return token
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	node, _ := DeviceID(r.Context())
	token := bearer(r)
	now := time.Now()
	if _, err := s.store.ResolveDeviceSession(r.Context(), node, token, now); err != nil {
		writeProblem(w, 401, "Authentication failed", "")
		return
	}
	if err := s.store.RevokeDeviceSession(r.Context(), node, token, now); err != nil {
		writeProblem(w, 500, "Session revocation failed", "")
		return
	}
	w.WriteHeader(204)
}
