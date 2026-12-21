package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPersonalizedHomeVisibilityAndProgress(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := s.db.ExecContext(ctx, s.q(q), args...); err != nil {
				t.Fatal(err)
			}
		}
		account, main, err := s.CreateAccount(ctx, "home@example.test", "Owner", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		node := strings.Repeat("a", 64)
		device, err := s.RequestDevice(ctx, node, "Mac", "macos")
		if err != nil {
			t.Fatal(err)
		}
		exec("UPDATE devices SET status=?,approved_at=?,locked_user_id=? WHERE id=?", "approved", timeArg(now), account.ID, device.ID)
		session, _, err := s.IssueDeviceSession(ctx, node, account.ID, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		unlock, _, err := s.IssueProfileUnlock(ctx, session, main, "", now)
		if err != nil {
			t.Fatal(err)
		}
		second := NewID()
		exec("INSERT INTO profiles(id,user_id,name) VALUES (?,?,?)", second, account.ID, "Other")
		other, _, err := s.IssueProfileUnlock(ctx, session, second, "", now)
		if err != nil {
			t.Fatal(err)
		}
		prefs, err := s.GetHomePreferences(ctx, session, unlock, now)
		if err != nil || !prefs.Valid() || prefs.AutoplayHero {
			t.Fatalf("default home preferences: %+v, %v", prefs, err)
		}
		prefs.Sections = []string{"favorites", "resume", "watchlist", "recent"}
		prefs.Hidden = []string{"recent"}
		prefs.AutoplayHero = true
		if err := s.SetHomePreferences(ctx, session, unlock, prefs, now); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetHomePreferences(ctx, session, unlock, now)
		if err != nil || !got.AutoplayHero || got.Sections[0] != "favorites" || len(got.Hidden) != 1 {
			t.Fatalf("saved home preferences: %+v, %v", got, err)
		}
		got, err = s.GetHomePreferences(ctx, session, other, now)
		if err != nil || got.AutoplayHero || got.Sections[0] != "resume" || len(got.Hidden) != 0 {
			t.Fatalf("home preferences leaked across profiles: %+v, %v", got, err)
		}
		prefs.Sections = []string{"resume", "resume", "watchlist", "recent"}
		if err := s.SetHomePreferences(ctx, session, unlock, prefs, now); err == nil {
			t.Fatal("invalid order accepted")
		}
		lib, hiddenLib := NewID(), NewID()
		exec("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) VALUES (?,?,?,?,?,?)", lib, "Films", "video", false, "movies", true)
		exec("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) VALUES (?,?,?,?,?,?)", hiddenLib, "Hidden", "video", true, "movies", true)
		for _, id := range []string{lib, hiddenLib} {
			exec("INSERT INTO library_grants(user_id,library_id,can_play) VALUES (?,?,?)", account.ID, id, true)
		}
		add := func(library, title string, added time.Time, missing bool) string {
			t.Helper()
			id := NewID()
			exec("INSERT INTO media_items(id,library_id,kind,title,sort_title,added_at) VALUES (?,?,?,?,?,?)", id, library, "movie", title, title, timeArg(added))
			var missingSince any
			if missing {
				missingSince = timeArg(now)
			}
			exec("INSERT INTO media_files(id,media_item_id,path,size_bytes,mtime,missing_since) VALUES (?,?,?,?,?,?)", NewID(), id, "/media/"+id+".mkv", 1024, timeArg(now), missingSince)
			return id
		}
		started := add(lib, "Started", now.Add(-time.Hour), false)
		finished := add(lib, "Finished", now, false)
		add(lib, "Missing", now, true)
		private := add(hiddenLib, "Private", now, false)
		// Even a user with a library grant cannot use the ordinary catalogue
		// or personal-state endpoints to access restricted media.
		if _, err := s.GetCatalogItem(ctx, session, unlock, private, now); err == nil {
			t.Fatal("restricted item exposed by catalogue")
		}
		if _, err := s.GetMediaFlags(ctx, session, unlock, private, now); err == nil {
			t.Fatal("restricted flags exposed")
		}
		if err := s.PutMediaFlags(ctx, session, unlock, private, MediaFlags{Favorite: true, Watchlist: true}, now); err == nil {
			t.Fatal("restricted item accepted into personal lists")
		}
		if err := s.PutVideoProgress(ctx, session, unlock, private, VideoProgress{Position: 12000}, now); err == nil {
			t.Fatal("restricted item accepted into resume")
		}
		// Simulate flags left over from an older policy: shelves must still hide them.
		exec("INSERT INTO profile_media_flags(profile_id,media_item_id,favorite,watchlist,updated_at) VALUES (?,?,?,?,?)", main, private, true, true, timeArg(now))
		exec("INSERT INTO profile_progress(profile_id,media_item_id,position,completed,updated_at) VALUES (?,?,?,?,?)", main, private, 12000, false, timeArg(now))
		if err := s.PutVideoProgress(ctx, session, unlock, started, VideoProgress{Position: 12000}, now); err != nil {
			t.Fatal(err)
		}
		if err := s.PutVideoProgress(ctx, session, unlock, finished, VideoProgress{Position: 60000, Completed: true}, now); err != nil {
			t.Fatal(err)
		}
		if err := s.PutMediaFlags(ctx, session, unlock, started, MediaFlags{Favorite: true, Watchlist: true}, now); err != nil {
			t.Fatal(err)
		}
		if flags, err := s.GetMediaFlags(ctx, session, other, started, now); err != nil || flags != (MediaFlags{}) {
			t.Fatalf("flags leaked between profiles: %+v, %v", flags, err)
		}
		home, err := s.GetPersonalizedHome(ctx, session, unlock, 12, now)
		if err != nil || len(home.Resume) != 1 || home.Resume[0].ID != started || home.Resume[0].Position != 12000 {
			t.Fatalf("resume %+v, %v", home.Resume, err)
		}
		if len(home.Favorites) != 1 || home.Favorites[0].ID != started || len(home.Watchlist) != 1 || home.Watchlist[0].ID != started {
			t.Fatalf("personal shelves: %+v", home)
		}
		if len(home.Recent) != 2 || home.Recent[0].ID != finished || home.Recent[1].ID != started {
			t.Fatalf("recent %+v", home.Recent)
		}
		home, err = s.GetPersonalizedHome(ctx, session, other, 12, now)
		if err != nil || len(home.Resume) != 0 || len(home.Favorites) != 0 || len(home.Watchlist) != 0 || len(home.Recent) != 2 || home.Recent[0].Position != 0 {
			t.Fatalf("profile isolation %+v, %v", home, err)
		}
		home, err = s.GetPersonalizedHome(ctx, session, unlock, 1, now)
		if err != nil || len(home.Recent) != 1 || home.Recent[0].ID != finished {
			t.Fatalf("shelf limit %+v, %v", home, err)
		}
		if err := s.PutVideoProgress(ctx, session, unlock, started, VideoProgress{}, now); err != nil {
			t.Fatal(err)
		}
		home, err = s.GetPersonalizedHome(ctx, session, unlock, 12, now)
		if err != nil || len(home.Resume) != 0 || len(home.Favorites) != 1 {
			t.Fatalf("cleared resume must preserve favorite: %+v, %v", home, err)
		}
		if err := s.PutMediaFlags(ctx, session, unlock, started, MediaFlags{Favorite: true}, now); err != nil {
			t.Fatal(err)
		}
		home, err = s.GetPersonalizedHome(ctx, session, unlock, 12, now)
		if err != nil || len(home.Watchlist) != 0 || len(home.Favorites) != 1 {
			t.Fatalf("watchlist removal: %+v, %v", home, err)
		}
		exec("UPDATE library_grants SET can_play=? WHERE user_id=? AND library_id=?", false, account.ID, lib)
		home, err = s.GetPersonalizedHome(ctx, session, unlock, 12, now)
		if err != nil || len(home.Resume) != 0 || len(home.Recent) != 0 || len(home.Favorites) != 0 || len(home.Watchlist) != 0 {
			t.Fatalf("revoked grant %+v, %v", home, err)
		}
		if _, err := s.GetPersonalizedHome(ctx, session, unlock, 12, now.Add(profileUnlockIdle+time.Minute)); err == nil {
			t.Fatal("expired unlock accepted")
		}
	})
}

func TestPrivateLibraryCannotBeActivatedAtCreation(t *testing.T) {
	s := &Store{}
	// Reject unsafe input before accessing the database, even if the caller
	// omits the explicit restriction flag.
	if _, err := s.CreateManagedLibraryWithRestriction(context.Background(), DeviceSession{}, "", "Private", "private", []string{"/media/private"}, true, false, time.Now()); err != ErrLibraryInvalid {
		t.Fatalf("private library activation accepted: %v", err)
	}
}
