package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/engine"
	enginev1 "github.com/lartheca/server/server-go/internal/gen/enginev1"
	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) createTicket(w http.ResponseWriter, r *http.Request) {
	s.issueTicket(w, r, "device")
}

func (s *Server) createInvitation(w http.ResponseWriter, r *http.Request) {
	s.issueTicket(w, r, "invite")
}

func (s *Server) issueTicket(w http.ResponseWriter, r *http.Request, purpose string) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	var target string
	uses, seconds := 1, 86400
	if purpose == "device" {
		var in struct {
			AccountID string `json:"account_id"`
			ExpiresIn *int   `json:"expires_in"`
		}
		if !decodeAccess(w, r, &in) {
			return
		}
		target = in.AccountID
		if in.ExpiresIn != nil {
			seconds = *in.ExpiresIn
		}
	} else {
		seconds = 604800
		var in struct {
			MaxUses   *int `json:"max_uses"`
			ExpiresIn *int `json:"expires_in"`
		}
		if !decodeAccess(w, r, &in) {
			return
		}
		if in.MaxUses != nil {
			uses = *in.MaxUses
		}
		if in.ExpiresIn != nil {
			seconds = *in.ExpiresIn
		}
	}
	if seconds < 1 || seconds > 604800 || uses < 1 || uses > 100 || len(target) > 128 {
		writeProblem(w, 400, "Invalid ticket parameters", "")
		return
	}
	prober, ok := s.engine.(engine.Prober)
	if !ok {
		writeProblem(w, 503, "Ticket engine unavailable", "")
		return
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	expires := now.Add(time.Duration(seconds) * time.Second)
	token, err := s.store.IssueTicket(r.Context(), session.UserID, purpose, target, uses, now, expires)
	if errors.Is(err, store.ErrTicketDenied) {
		writeProblem(w, 403, "Ticket issuance denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Ticket issuance failed", "")
		return
	}
	delivered := false
	defer func() {
		if !delivered {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := s.store.CancelTicket(ctx, token, time.Now()); err != nil {
				s.log.Error("failed to cancel undelivered ticket")
			}
		}
	}()
	conn, err := engine.Dial(prober.Socket)
	if err != nil {
		writeProblem(w, 503, "Ticket engine unavailable", "")
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	kind := enginev1.TicketPurpose_TICKET_PURPOSE_DEVICE
	if purpose == "invite" {
		kind = enginev1.TicketPurpose_TICKET_PURPOSE_INVITE
	}
	resp, err := enginev1.NewEngineServiceClient(conn).MakeTicket(ctx, &enginev1.MakeTicketRequest{Token: token, Purpose: kind})
	if err != nil || resp.GetTicket() == "" {
		writeProblem(w, 503, "Ticket engine unavailable", "")
		return
	}
	delivered = true
	writeJSON(w, 201, map[string]any{"ticket": resp.GetTicket(), "expires_at": expires})
}

func (s *Server) redeemDeviceTicket(w http.ResponseWriter, r *http.Request) {
	s.redeemTicket(w, r, "device")
}

func (s *Server) redeemInvitation(w http.ResponseWriter, r *http.Request) {
	s.redeemTicket(w, r, "invite")
}

func (s *Server) redeemTicket(w http.ResponseWriter, r *http.Request, purpose string) {
	w.Header().Set("Cache-Control", "no-store")
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	var in struct {
		Token      string `json:"token"`
		DeviceName string `json:"device_name"`
		Platform   string `json:"platform"`
		Shared     bool   `json:"shared"`
		Email      string `json:"email"`
		Password   string `json:"password"`
		Profile    string `json:"profile_name"`
		PIN        string `json:"pin"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.DeviceName) == "" || len(in.DeviceName) > 128 ||
		strings.TrimSpace(in.Platform) == "" || len(in.Platform) > 64 {
		writeProblem(w, 400, "Invalid device details", "")
		return
	}
	if _, err := store.OpaqueTokenDigest(in.Token); err != nil {
		writeProblem(w, 401, "Ticket denied", "")
		return
	}
	node, _ := DeviceID(r.Context())
	input := store.TicketRedemption{Token: in.Token, NodeID: node, DeviceName: in.DeviceName, Platform: in.Platform, Shared: in.Shared}
	if purpose == "invite" {
		email, err := mail.ParseAddress(in.Email)
		if err != nil || email.Address != in.Email || len(in.Email) > 254 ||
			len(in.Password) < 12 || len(in.Password) > 1024 ||
			strings.TrimSpace(in.Profile) == "" || len(in.Profile) > 128 ||
			(in.PIN != "" && (len(in.PIN) < 4 || len(in.PIN) > 12 || strings.IndexFunc(in.PIN, func(c rune) bool { return c < '0' || c > '9' }) >= 0)) {
			writeProblem(w, 400, "Invalid invitation details", "")
			return
		}
		input.Email, input.ProfileName = in.Email, in.Profile
		input.PasswordHash, err = auth.HashSecret(in.Password)
		if err != nil {
			writeProblem(w, 400, "Invalid password", "")
			return
		}
		if in.PIN != "" {
			input.PINHash, err = auth.HashSecret(in.PIN)
			if err != nil {
				writeProblem(w, 400, "Invalid PIN", "")
				return
			}
		}
	} else if in.Email != "" || in.Password != "" || in.Profile != "" || in.PIN != "" {
		writeProblem(w, 400, "Unexpected account fields", "")
		return
	}
	err := s.store.RedeemTicket(r.Context(), purpose, input, time.Now())
	if errors.Is(err, store.ErrTicketDenied) {
		writeProblem(w, 401, "Ticket denied", "")
		return
	}
	if err != nil {
		writeProblem(w, 500, "Ticket redemption failed", "")
		return
	}
	if purpose == "invite" {
		w.WriteHeader(201)
		return
	}
	writeJSON(w, 200, map[string]string{"status": "approved"})
}
