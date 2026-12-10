package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestAccountPersistence(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		a, profile, err := s.CreateAccount(ctx, "owner@example.test", "Owner", "test-password-hash", "Owner", "test-pin-hash", true)
		if err != nil {
			t.Fatal(err)
		}
		if a.ID == "" || profile == "" || !a.IsAdmin || !a.CanApproveDevices {
			t.Fatalf("unexpected account metadata: %+v", a)
		}
		got, err := s.AccountByEmail(ctx, "OWNER@example.test")
		if err != nil || got != a {
			t.Fatalf("account lookup: %+v, %v", got, err)
		}
		var main bool
		var owner string
		if err := s.db.QueryRowContext(ctx, s.q(`SELECT user_id, is_main FROM profiles WHERE id = ?`), profile).Scan(&owner, &main); err != nil || owner != a.ID || !main {
			t.Fatalf("main profile: owner=%s main=%v err=%v", owner, main, err)
		}
		if _, _, err := s.CreateAccount(ctx, "OWNER@example.test", "Duplicate", "hash", "Main", "", false); err == nil {
			t.Fatal("duplicate account accepted")
		}
		if _, _, err := s.CreateAccount(ctx, "missing-pin@example.test", "Admin", "hash", "Main", "", true); err == nil {
			t.Fatal("admin without PIN hash accepted")
		}
		if _, err := s.AccountByEmail(ctx, "missing-pin@example.test"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unexpected account: %v", err)
		}
	})
}
