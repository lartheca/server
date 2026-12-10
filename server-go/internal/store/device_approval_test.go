package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDeviceApproval(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		admin, _, err := s.CreateAccount(ctx, "admin@example.test", "Admin", "hash", "Main", "pin", true)
		if err != nil {
			t.Fatal(err)
		}
		delegate, profile, err := s.CreateAccount(ctx, "delegate@example.test", "Delegate", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		node := strings.Repeat("c", 64)
		d, err := s.RequestDevice(ctx, node, "Phone", "ios")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ApproveDevice(ctx, d.ID, delegate.ID, now); !errors.Is(err, ErrDeviceDenied) {
			t.Fatalf("ordinary account approval: %v", err)
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE users SET can_approve_devices = ? WHERE id = ?`), true, delegate.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ApproveDevice(ctx, d.ID, delegate.ID, now); !errors.Is(err, ErrDeviceDenied) {
			t.Fatalf("unaddressed request approval: %v", err)
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE devices SET requested_user_id = ? WHERE id = ?`), delegate.ID, d.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ApproveDevice(ctx, d.ID, delegate.ID, now); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.IssueDeviceSession(ctx, node, admin.ID, now, now.Add(time.Hour)); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("delegated device allowed another account: %v", err)
		}
		session, token, err := s.IssueDeviceSession(ctx, node, delegate.ID, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		_, digest := NewOpaqueToken()
		if _, err := s.db.ExecContext(ctx, s.q(`INSERT INTO profile_unlocks(id, session_id, user_id, profile_id, token_hash, expires_at) VALUES (?, ?, ?, ?, ?, ?)`), NewID(), session.ID, delegate.ID, profile, digest, timeArg(now.Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
		other, err := s.RequestDevice(ctx, strings.Repeat("d", 64), "TV", "tvos")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ApproveDevice(ctx, other.ID, admin.ID, now); err != nil {
			t.Fatal(err)
		}
		if err := s.RevokeDevice(ctx, other.ID, delegate.ID, now); !errors.Is(err, ErrDeviceDenied) {
			t.Fatalf("delegate revoked unrelated device: %v", err)
		}
		if err := s.RevokeDevice(ctx, d.ID, delegate.ID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ResolveDeviceSession(ctx, node, token, now); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("revoked session remained usable: %v", err)
		}
		var n int
		if err := s.db.QueryRowContext(ctx, s.q(`SELECT count(*) FROM device_sessions WHERE id = ? AND revoked_at IS NOT NULL`), session.ID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("session not marked revoked: %d, %v", n, err)
		}
		if err := s.db.QueryRowContext(ctx, s.q(`SELECT count(*) FROM profile_unlocks WHERE session_id = ?`), session.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("profile unlock survived revocation: %d, %v", n, err)
		}
		if err := s.ApproveDevice(ctx, d.ID, admin.ID, now); !errors.Is(err, ErrDeviceDenied) {
			t.Fatalf("revoked device reapproved: %v", err)
		}
	})
}
