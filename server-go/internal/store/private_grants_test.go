package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPrivateGrantHierarchy(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := s.db.ExecContext(ctx, s.q(q), args...); err != nil {
				t.Fatal(err)
			}
		}
		account, main, err := s.CreateAccount(ctx, "private@example.test", "Owner", "hash", "Main", "main-pin-hash", true)
		if err != nil {
			t.Fatal(err)
		}
		node := strings.Repeat("b", 64)
		device, err := s.RequestDevice(ctx, node, "Mac", "macos")
		if err != nil {
			t.Fatal(err)
		}
		exec("UPDATE devices SET status=?,approved_at=?,locked_user_id=? WHERE id=?", "approved", timeArg(now), account.ID, device.ID)
		session, _, err := s.IssueDeviceSession(ctx, node, account.ID, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		unlock, _, err := s.IssueProfileUnlock(ctx, session, main, "main-pin-hash", now)
		if err != nil {
			t.Fatal(err)
		}
		adult, child, noPIN := NewID(), NewID(), NewID()
		exec("INSERT INTO profiles(id,user_id,name,pin_hash) VALUES (?,?,?,?)", adult, account.ID, "Other", "adult-pin")
		exec("INSERT INTO profiles(id,user_id,name,pin_hash,max_age) VALUES (?,?,?,?,?)", child, account.ID, "Child", "child-pin", 12)
		exec("INSERT INTO profiles(id,user_id,name) VALUES (?,?,?)", noPIN, account.ID, "No PIN")
		otherUnlock, _, err := s.IssueProfileUnlock(ctx, session, adult, "adult-pin", now)
		if err != nil {
			t.Fatal(err)
		}
		get := func(token string) PrivateAccess {
			t.Helper()
			got, err := s.PrivateAccess(ctx, session, token, now)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if a := get(unlock); a.AccountAllowed || a.ProfileAllowed || a.CanManage {
			t.Fatalf("default access must be denied: %+v", a)
		}
		if err := s.SetPrivateProfile(ctx, session, unlock, main, true, now); err == nil {
			t.Fatal("delegation without account grant")
		}
		if err := s.SetPrivateAccount(ctx, session, unlock, account.ID, true, now); err != nil {
			t.Fatal(err)
		}
		if a := get(unlock); !a.AccountAllowed || !a.CanManage || a.ProfileAllowed {
			t.Fatalf("account grant must not imply profile grant: %+v", a)
		}
		for _, id := range []string{child, noPIN, NewID()} {
			if err := s.SetPrivateProfile(ctx, session, unlock, id, true, now); err == nil {
				t.Fatal("ineligible profile grant accepted")
			}
		}
		if err := s.SetPrivateProfile(ctx, session, otherUnlock, adult, true, now); err == nil {
			t.Fatal("secondary profile self-authorized")
		}
		if err := s.SetPrivateAccount(ctx, session, otherUnlock, account.ID, true, now); err == nil {
			t.Fatal("secondary profile changed account grant")
		}
		if err := s.SetPrivateProfile(ctx, session, unlock, adult, true, now); err != nil {
			t.Fatal(err)
		}
		if a := get(otherUnlock); !a.ProfileAllowed || a.CanManage {
			t.Fatalf("explicit secondary access: %+v", a)
		}
		if _, _, err := s.IssuePrivateUnlock(ctx, session, unlock, "main-pin-hash", now); err == nil {
			t.Fatal("account permission alone issued private token")
		}
		if _, _, err := s.IssuePrivateUnlock(ctx, session, otherUnlock, "wrong", now); err == nil {
			t.Fatal("wrong verified PIN hash accepted")
		}
		token, expiry, err := s.IssuePrivateUnlock(ctx, session, otherUnlock, "adult-pin", now)
		if err != nil || expiry.Sub(now) != privateUnlockLifetime {
			t.Fatalf("private unlock: %v %v", expiry, err)
		}
		if err := s.ResolvePrivateUnlock(ctx, session, otherUnlock, token, now); err != nil {
			t.Fatal(err)
		}
		if err := s.ResolvePrivateUnlock(ctx, session, unlock, token, now); err == nil {
			t.Fatal("private token transferable between profile unlocks")
		}
		if err := s.ResolvePrivateUnlock(ctx, session, otherUnlock, token, expiry); err == nil {
			t.Fatal("expired private token accepted")
		}
		if err := s.RevokePrivateUnlock(ctx, session, otherUnlock, token); err != nil {
			t.Fatal(err)
		}
		if err := s.ResolvePrivateUnlock(ctx, session, otherUnlock, token, now); err == nil {
			t.Fatal("explicitly locked token accepted")
		}
		token, _, err = s.IssuePrivateUnlock(ctx, session, otherUnlock, "adult-pin", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetPrivateAccount(ctx, session, unlock, account.ID, false, now); err != nil {
			t.Fatal(err)
		}
		if err := s.ResolvePrivateUnlock(ctx, session, otherUnlock, token, now); err == nil {
			t.Fatal("account revocation did not invalidate private token")
		}
		if a := get(otherUnlock); a.ProfileAllowed || a.AccountAllowed {
			t.Fatalf("revoked access survived: %+v", a)
		}
		if err := s.SetPrivateAccount(ctx, session, unlock, account.ID, true, now); err != nil {
			t.Fatal(err)
		}
		if a := get(otherUnlock); a.ProfileAllowed {
			t.Fatalf("old profile grant restored after account reauthorization: %+v", a)
		}
	})
}
