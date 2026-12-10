package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestManagedLibraryEditing(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		admin, main, err := s.CreateAccount(ctx, "library-edit-admin@example.test", "Admin", "hash", "Main", "pin", true)
		if err != nil {
			t.Fatal(err)
		}
		ordinary, profile, err := s.CreateAccount(ctx, "library-edit-user@example.test", "User", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		authorize := func(accountID, profileID, peer, pin string) (DeviceSession, string) {
			t.Helper()
			device, err := s.RequestDevice(ctx, peer, "Test device", "macos")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, s.q("UPDATE devices SET status=?,approved_at=?,locked_user_id=? WHERE id=?"), "approved", timeArg(now), accountID, device.ID); err != nil {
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
		as, au := authorize(admin.ID, main, strings.Repeat("a", 64), "pin")
		us, uu := authorize(ordinary.ID, profile, strings.Repeat("b", 64), "")
		lib, err := s.CreateManagedLibrary(ctx, as, au, "Movies", "movies", []string{"/media/movies"}, true, now)
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.CreateManagedLibrary(ctx, as, au, "Other", "movies", []string{"/media/other"}, false, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateManagedLibrary(ctx, us, uu, lib.ID, "Unauthorized", []string{"/media/movies"}, now); !errors.Is(err, ErrAppearanceDenied) {
			t.Fatalf("ordinary edit accepted: %v", err)
		}
		if err := s.UpdateManagedLibrary(ctx, as, au, lib.ID, "Lost root", []string{"/media/extra"}, now); !errors.Is(err, ErrLibraryConflict) {
			t.Fatalf("existing root removed: %v", err)
		}
		if err := s.UpdateManagedLibrary(ctx, as, au, lib.ID, "Overlap", []string{"/media/movies", "/media/other/subfolder"}, now); !errors.Is(err, ErrLibraryConflict) {
			t.Fatalf("overlapping root accepted: %v", err)
		}
		if err := s.UpdateManagedLibrary(ctx, as, au, lib.ID, "Renamed", []string{"/media/movies", "/media/extra"}, now); err != nil {
			t.Fatal(err)
		}
		libs, err := s.ListManagedLibraries(ctx, as, au, now)
		if err != nil {
			t.Fatal(err)
		}
		var renamed bool
		for _, got := range libs {
			if got.ID == lib.ID {
				renamed = got.Name == "Renamed" && len(got.Paths) == 2 && got.MediaType == "movies" && got.Enabled
			}
		}
		if !renamed {
			t.Fatalf("unexpected library state: %+v", libs)
		}
		if err := s.DeleteEmptyManagedLibrary(ctx, us, uu, other.ID, now); !errors.Is(err, ErrAppearanceDenied) {
			t.Fatalf("ordinary deletion accepted: %v", err)
		}
		if err := s.DeleteEmptyManagedLibrary(ctx, as, au, lib.ID, now); !errors.Is(err, ErrLibraryConflict) {
			t.Fatalf("enabled library removed: %v", err)
		}
		if err := s.SetLibraryEnabled(ctx, as, au, lib.ID, false, now); err != nil {
			t.Fatal(err)
		}
		item := NewID()
		if _, err := s.db.ExecContext(ctx, s.q("INSERT INTO media_items(id,library_id,kind,title,sort_title) VALUES (?,?,?,?,?)"), item, lib.ID, "movie", "Test", "Test"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteEmptyManagedLibrary(ctx, as, au, lib.ID, now); !errors.Is(err, ErrLibraryConflict) {
			t.Fatalf("populated library removed: %v", err)
		}
		var count int
		if err := s.db.QueryRowContext(ctx, s.q("SELECT count(*) FROM media_items WHERE id=?"), item).Scan(&count); err != nil || count != 1 {
			t.Fatalf("catalogue content lost: %d %v", count, err)
		}
		if err := s.DeleteEmptyManagedLibrary(ctx, as, au, other.ID, now); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRowContext(ctx, s.q("SELECT count(*) FROM libraries WHERE id=?"), other.ID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("empty library not removed: %d %v", count, err)
		}
	})
}
