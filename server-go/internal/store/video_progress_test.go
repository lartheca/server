package store

import (
    "context"
    "errors"
    "strings"
    "testing"
    "time"
)

func TestVideoProgressProfileIsolation(t *testing.T) {
    forEachDB(t, func(t *testing.T, s *Store) {
        ctx := context.Background()
        now := time.Now().UTC().Truncate(time.Millisecond)
        a, main, err := s.CreateAccount(ctx, "progress@example.test", "Owner", "hash", "Main", "", false)
        if err != nil { t.Fatal(err) }
        node := strings.Repeat("a", 64)
        d, err := s.RequestDevice(ctx, node, "Phone", "ios")
        if err != nil { t.Fatal(err) }
        exec := func(q string, args ...any) {
            t.Helper()
            if _, err := s.db.ExecContext(ctx, s.q(q), args...); err != nil { t.Fatal(err) }
        }
        exec("UPDATE devices SET status=?,approved_at=?,locked_user_id=? WHERE id=?", "approved", timeArg(now), a.ID, d.ID)
        session, _, err := s.IssueDeviceSession(ctx, node, a.ID, now, now.Add(time.Hour))
        if err != nil { t.Fatal(err) }
        unlock, _, err := s.IssueProfileUnlock(ctx, session, main, "", now)
        if err != nil { t.Fatal(err) }
        second := NewID()
        exec("INSERT INTO profiles(id,user_id,name) VALUES (?,?,?)", second, a.ID, "Other")
        other, _, err := s.IssueProfileUnlock(ctx, session, second, "", now)
        if err != nil { t.Fatal(err) }
        lib, item := NewID(), NewID()
        exec("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) VALUES (?,?,?,?,?,?)", lib, "Movies", "video", false, "movies", true)
        exec("INSERT INTO library_grants(user_id,library_id,can_play) VALUES (?,?,?)", a.ID, lib, true)
        exec("INSERT INTO media_items(id,library_id,kind,title,sort_title) VALUES (?,?,?,?,?)", item, lib, "movie", "Film", "Film")
        check := func(token string, want VideoProgress) {
            t.Helper()
            got, err := s.GetVideoProgress(ctx, session, token, item, now)
            if err != nil || got != want { t.Fatalf("progress got %+v, %v; want %+v", got, err, want) }
        }
        check(unlock, VideoProgress{})
        first := VideoProgress{Position: 12345}
        if err := s.PutVideoProgress(ctx, session, unlock, item, first, now); err != nil { t.Fatal(err) }
        check(unlock, first)
        check(other, VideoProgress{})
        done := VideoProgress{Position: 30000, Completed: true}
        if err := s.PutVideoProgress(ctx, session, unlock, item, done, now); err != nil { t.Fatal(err) }
        check(unlock, done)
        check(other, VideoProgress{})
        if _, err := s.GetVideoProgress(ctx, session, unlock, item, now.Add(16*time.Minute)); !errors.Is(err, ErrLibraryNotFound) { t.Fatalf("expired unlock: %v", err) }
        exec("UPDATE profiles SET max_age=? WHERE id=?", 12, second)
        if err := s.PutVideoProgress(ctx, session, other, item, first, now); !errors.Is(err, ErrLibraryNotFound) { t.Fatalf("age restricted: %v", err) }
        exec("UPDATE library_grants SET can_play=? WHERE user_id=? AND library_id=?", false, a.ID, lib)
        if err := s.PutVideoProgress(ctx, session, unlock, item, first, now); !errors.Is(err, ErrLibraryNotFound) { t.Fatalf("revoked grant: %v", err) }
        if _, err := s.GetVideoProgress(ctx, session, unlock, item, now); !errors.Is(err, ErrLibraryNotFound) { t.Fatalf("revoked grant read: %v", err) }
    })
}
