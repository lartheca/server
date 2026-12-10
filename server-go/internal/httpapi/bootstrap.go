package httpapi

import (
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		Token       string `json:"token"`
		Email       string `json:"email"`
		Password    string `json:"password"`
		ProfileName string `json:"profile_name"`
		PIN         string `json:"pin"`
		DeviceName  string `json:"device_name"`
		Platform    string `json:"platform"`
		Shared      bool   `json:"shared"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	email, err := mail.ParseAddress(in.Email)
	if err != nil || email.Address != in.Email || len(in.Email) > 254 ||
		len(in.Password) < 12 || len(in.Password) > 1024 ||
		len(in.PIN) < 4 || len(in.PIN) > 12 || strings.IndexFunc(in.PIN, func(r rune) bool { return r < '0' || r > '9' }) >= 0 ||
		strings.TrimSpace(in.ProfileName) == "" || len(in.ProfileName) > 128 ||
		strings.TrimSpace(in.DeviceName) == "" || len(in.DeviceName) > 128 ||
		strings.TrimSpace(in.Platform) == "" || len(in.Platform) > 64 {
		writeProblem(w, 400, "Invalid setup request", "")
		return
	}
	if _, err := store.OpaqueTokenDigest(in.Token); err != nil {
		writeProblem(w, 401, "Setup denied", "")
		return
	}
	passwordHash, err := auth.HashSecret(in.Password)
	if err != nil {
		writeProblem(w, 400, "Invalid password", "")
		return
	}
	pinHash, err := auth.HashSecret(in.PIN)
	if err != nil {
		writeProblem(w, 400, "Invalid PIN", "")
		return
	}
	node, _ := DeviceID(r.Context())
	err = s.store.CompleteBootstrap(r.Context(), store.BootstrapInput{
		Token: in.Token, NodeID: node, Email: in.Email, PasswordHash: passwordHash,
		ProfileName: in.ProfileName, PINHash: pinHash, DeviceName: in.DeviceName,
		Platform: in.Platform, Shared: in.Shared,
	}, time.Now())
	if errors.Is(err, store.ErrBootstrapDenied) {
		writeProblem(w, 401, "Setup denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Setup failed", "")
		return
	}
	w.WriteHeader(201)
}
