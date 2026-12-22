package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestManagedProfileSettings(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		admin, adminProfile, err := s.CreateAccount(ctx, "admin-profiles@example.test", "Admin", "hash", "Main", "admin-pin", true)
		if err != nil {
			t.Fatal(err)
		}
		user, main, err := s.CreateAccount(ctx, "user-profiles@example.test", "User", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		other, _, err := s.CreateAccount(ctx, "other-profiles@example.test", "Other", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		authorize := func(accountID, profileID, peer, pin string) (DeviceSession, string) {
			t.Helper()
			device, err := s.RequestDevice(ctx, peer, "Test device", "macos")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, s.q("UPDATE devices SET status = ?, approved_at = ?, locked_user_id = ? WHERE id = ?"), "approved", timeArg(now), accountID, device.ID); err != nil {
				t.Fatal(err)
			}
			session, _, err := s.IssueDeviceSession(ctx, peer, accountID, now, now.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			unlock, _, err := s.IssueProfileUnlock(ctx, session, profileID, pin, now)
			if err != nil {
				t.Fatal(err)
			}
			return session, unlock
		}
		as, au := authorize(admin.ID, adminProfile, strings.Repeat("a", 64), "admin-pin")
		us, uu := authorize(user.ID, main, strings.Repeat("b", 64), "")
		child, err := s.CreateSecondaryProfile(ctx, us, uu, "Child", "cat", "", nil, now)
		if err != nil {
			t.Fatal(err)
		}
		otherChild, err := s.CreateSecondaryProfile(ctx, as, au, "Admin child", "dog", "", nil, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.IssueProfileUnlock(ctx, us, child.ID, "", now); err != nil {
			t.Fatal(err)
		}
		list, err := s.ListManagedProfiles(ctx, as, au, user.ID, now)
		if err != nil || len(list) != 2 || list[1].ID != child.ID || list[1].PINRequired {
			t.Fatalf("unexpected managed profiles: %+v, %v", list, err)
		}
		if _, err := s.ListManagedProfiles(ctx, us, uu, user.ID, now); !errors.Is(err, ErrAppearanceDenied) {
			t.Fatalf("ordinary account read managed profiles: %v", err)
		}
		if _, err := s.ListManagedProfiles(ctx, as, uu, user.ID, now); !errors.Is(err, ErrAppearanceDenied) {
			t.Fatalf("cross-session unlock accepted: %v", err)
		}
		age := 12
		for _, attempt := range []struct {
			session DeviceSession
			unlock, account, profile string
		}{
			{us, uu, user.ID, child.ID},
			{as, au, other.ID, child.ID},
			{as, au, user.ID, main},
			{as, au, admin.ID, otherChild.ID},
		} {
			if err := s.UpdateManagedProfileAge(ctx, attempt.session, attempt.unlock, attempt.account, attempt.profile, &age, now); !errors.Is(err, ErrAppearanceDenied) {
				t.Fatalf("forbidden profile update accepted: %v", err)
			}
		}
		if err := s.UpdateManagedProfileAge(ctx, as, au, user.ID, child.ID, &age, now); err != nil {
			t.Fatal(err)
		}
		list, err = s.ListProfiles(ctx, user.ID)
		if err != nil || len(list) != 2 || list[1].MaxAge == nil || *list[1].MaxAge != age {
			t.Fatalf("restriction not saved: %+v %v", list, err)
		}
		var unlocks int
		if err := s.db.QueryRowContext(ctx, s.q("SELECT count(*) FROM profile_unlocks WHERE profile_id = ?"), child.ID).Scan(&unlocks); err != nil || unlocks != 0 {
			t.Fatalf("target unlock not revoked: %d %v", unlocks, err)
		}
		if err := s.UpdateManagedProfileAge(ctx, as, au, user.ID, child.ID, nil, now.Add(16*time.Minute)); !errors.Is(err, ErrAppearanceDenied) {
			t.Fatalf("expired admin unlock accepted: %v", err)
		}
	})
}
