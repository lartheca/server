package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTickets(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		admin, _, err := s.CreateAccount(ctx, "admin@example.test", "Admin", "hash", "Main", "pin", true)
		if err != nil {
			t.Fatal(err)
		}
		user, _, err := s.CreateAccount(ctx, "user@example.test", "User", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.IssueTicket(ctx, user.ID, "device", "", 1, now, now.Add(time.Hour)); !errors.Is(err, ErrTicketDenied) {
			t.Fatalf("ordinary account issued ticket: %v", err)
		}
		token, err := s.IssueTicket(ctx, admin.ID, "device", user.ID, 1, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		in := TicketRedemption{Token: token, NodeID: strings.Repeat("a", 64), DeviceName: "Phone", Platform: "ios"}
		if err := s.RedeemTicket(ctx, "device", in, now.Add(time.Hour)); !errors.Is(err, ErrTicketDenied) {
			t.Fatalf("expired ticket accepted: %v", err)
		}
		if err := s.RedeemTicket(ctx, "device", in, now); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.IssueDeviceSession(ctx, in.NodeID, admin.ID, now, now.Add(time.Hour)); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("locked device accepted other account: %v", err)
		}
		if _, _, err := s.IssueDeviceSession(ctx, in.NodeID, user.ID, now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		in.NodeID = strings.Repeat("b", 64)
		if err := s.RedeemTicket(ctx, "device", in, now); !errors.Is(err, ErrTicketDenied) {
			t.Fatalf("ticket replay: %v", err)
		}
		in.Token, err = s.IssueTicket(ctx, admin.ID, "invite", "", 2, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		in.Email, in.PasswordHash, in.ProfileName = user.Email, "hash", "Main"
		if err := s.RedeemTicket(ctx, "invite", in, now); !errors.Is(err, ErrTicketDenied) {
			t.Fatalf("duplicate account accepted: %v", err)
		}
		in.Email = "first@example.test"
		if err := s.RedeemTicket(ctx, "invite", in, now); err != nil {
			t.Fatal(err)
		}
		d, err := s.DeviceByNodeID(ctx, in.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RevokeDevice(ctx, d.ID, admin.ID, now); err != nil {
			t.Fatal(err)
		}
		in.Email = "second@example.test"
		if err := s.RedeemTicket(ctx, "invite", in, now); !errors.Is(err, ErrTicketDenied) {
			t.Fatalf("revoked device redeemed invite: %v", err)
		}
		in.NodeID = strings.Repeat("c", 64)
		if err := s.RedeemTicket(ctx, "invite", in, now); err != nil {
			t.Fatal(err)
		}
		in.NodeID, in.Email = strings.Repeat("d", 64), "third@example.test"
		if err := s.RedeemTicket(ctx, "invite", in, now); !errors.Is(err, ErrTicketDenied) {
			t.Fatalf("invite use limit exceeded: %v", err)
		}
	})
}
