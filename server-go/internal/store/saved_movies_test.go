package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSavedMovieWithoutLocalFile(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Millisecond)
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := s.db.ExecContext(ctx, s.q(q), args...); err != nil {
				t.Fatal(err)
			}
		}
		account, main, err := s.CreateAccount(ctx, "saved@example.test", "Owner", "hash", "Main", "", false)
		if err != nil {
			t.Fatal(err)
		}
		node := strings.Repeat("c", 64)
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
		lib := NewID()
		exec("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) VALUES (?,?,?,?,?,?)", lib, "Films", "video", false, "movies", true)
		exec("INSERT INTO library_grants(user_id,library_id,can_play) VALUES (?,?,?)", account.ID, lib, true)
		movie := SavedMovie{ID: 123, Title: "Test", MediaFlags: MediaFlags{Favorite: true, Watchlist: true}}
		if err := s.PutSavedMovie(ctx, session, unlock, movie, now); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetSavedMovieFlags(ctx, session, unlock, 123, now)
		if err != nil || got != movie.MediaFlags {
			t.Fatalf("saved flags: %+v, %v", got, err)
		}
		rows, err := s.ListSavedMovies(ctx, session, unlock, 20, now)
		if err != nil || len(rows) != 1 || rows[0].ID != 123 {
			t.Fatalf("saved movies: %+v, %v", rows, err)
		}
		got, err = s.GetSavedMovieFlags(ctx, session, other, 123, now)
		if err != nil || got != (MediaFlags{}) {
			t.Fatalf("profile isolation: %+v, %v", got, err)
		}
		movie.MediaFlags = MediaFlags{}
		if err := s.PutSavedMovie(ctx, session, unlock, movie, now); err != nil {
			t.Fatal(err)
		}
		rows, err = s.ListSavedMovies(ctx, session, unlock, 20, now)
		if err != nil || len(rows) != 0 {
			t.Fatalf("removed titles: %+v, %v", rows, err)
		}
		exec("UPDATE libraries SET is_restricted=? WHERE id=?", true, lib)
		if err := s.PutSavedMovie(ctx, session, unlock, movie, now); err == nil {
			t.Fatal("saved flags accepted without ordinary library")
		}
		if _, err := s.GetSavedMovieFlags(ctx, session, unlock, 123, now); err == nil {
			t.Fatal("saved flags exposed without ordinary library")
		}
	})
}
