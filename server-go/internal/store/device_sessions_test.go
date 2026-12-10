package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDeviceSessions(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		a, _, err := s.CreateAccount(ctx, "session@example.test", "Owner", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		b, _, err := s.CreateAccount(ctx, "other@example.test", "Other", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		node := strings.Repeat("a", 64)
		other := strings.Repeat("b", 64)
		d, err := s.RequestDevice(ctx, node, "Phone", "ios")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.IssueDeviceSession(ctx, node, a.ID, now, now.Add(time.Hour)); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("pending device: %v", err)
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE devices SET status = ?, approved_at = ?, locked_user_id = ? WHERE id = ?`), "approved", timeArg(now), a.ID, d.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.IssueDeviceSession(ctx, node, b.ID, now, now.Add(time.Hour)); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("wrong account: %v", err)
		}
		session, token, err := s.IssueDeviceSession(ctx, node, a.ID, now, now.Add(time.Hour))
		if err != nil || session.DeviceID != d.ID || session.UserID != a.ID || token == "" {
			t.Fatalf("session issuance failed: %v", err)
		}
		digest, _ := OpaqueTokenDigest(token)
		var stored string
		if err := s.db.QueryRowContext(ctx, s.q(`SELECT token_hash FROM device_sessions WHERE id = ?`), session.ID).Scan(&stored); err != nil || stored != digest || stored == token {
			t.Fatal("only the token digest must be persisted")
		}
		got, err := s.ResolveDeviceSession(ctx, node, token, now)
		if err != nil || got != session {
			t.Fatalf("resolve session: %v", err)
		}
		if _, err := s.ResolveDeviceSession(ctx, other, token, now); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("wrong device: %v", err)
		}
		if _, err := s.ResolveDeviceSession(ctx, node, token, session.ExpiresAt); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("expired session: %v", err)
		}
		if err := s.RevokeDeviceSession(ctx, other, token, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ResolveDeviceSession(ctx, node, token, now); err != nil {
			t.Fatal("wrong device revoked a valid session")
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE users SET disabled_at = ? WHERE id = ?`), timeArg(now), a.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ResolveDeviceSession(ctx, node, token, now); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("disabled account: %v", err)
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE users SET disabled_at = NULL WHERE id = ?`), a.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.RevokeDeviceSession(ctx, node, token, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ResolveDeviceSession(ctx, node, token, now); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("revoked session: %v", err)
		}
		_, token2, err := s.IssueDeviceSession(ctx, node, a.ID, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE devices SET status = ? WHERE id = ?`), "revoked", d.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ResolveDeviceSession(ctx, node, token2, now); !errors.Is(err, ErrSessionDenied) {
			t.Fatalf("revoked device: %v", err)
		}
	})
}
