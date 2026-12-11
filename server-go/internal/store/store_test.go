package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/lartheca/server/server-go/internal/library"
)

func TestNewID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a := NewID()
	time.Sleep(2 * time.Millisecond)
	b := NewID()
	if !re.MatchString(a) || !re.MatchString(b) {
		t.Fatalf("not UUIDv7: %s %s", a, b)
	}
	if a >= b {
		t.Fatalf("IDs not time-ordered: %s >= %s", a, b)
	}
}

func TestSortTitle(t *testing.T) {
	for in, want := range map[string]string{
		"The Matrix": "matrix", "L'Odyssée": "odyssée", "Les Misérables": "misérables",
		"A": "a", "2001: A Space Odyssey": "2001: a space odyssey", "...And Justice": "and justice",
	} {
		if got := SortTitle(in); got != want {
			t.Errorf("SortTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTimeRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 4, 5, 123_000_000, time.UTC)
	var got time.Time
	err := dbTime{&got}.Scan(timeArg(now))
	if err != nil || !got.Equal(now) {
		t.Fatalf("round trip: %v, %v", got, err)
	}
}

func TestOpenWithoutDriver(t *testing.T) {
	if slices.Contains(sql.Drivers(), DriverName) {
		t.Skip("driver registered")
	}
	if _, err := Open(context.Background(), Options{Dialect: SQLite, DSN: ":memory:", MaxConns: 1}); err != ErrNoDriver {
		t.Fatalf("err = %v, want ErrNoDriver", err)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		applied, err := s.Migrate(context.Background(), migrationsDir())
		if err != nil || len(applied) != 0 {
			t.Fatalf("second migrate: applied=%v err=%v", applied, err)
		}
	})
}

func TestLibraryStore(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()

		m1, err := s.EnsureMovie(ctx, "lib", library.Movie{Title: "The Matrix", Year: 1999})
		if err != nil {
			t.Fatal(err)
		}
		m2, _ := s.EnsureMovie(ctx, "lib", library.Movie{Title: "The Matrix", Year: 1999})
		if m1 != m2 {
			t.Fatal("EnsureMovie created a duplicate")
		}

		ep := library.Episode{Series: "Show", Season: 1, Episode: 2, EndEpisode: 3, Title: "Two"}
		e1, err := s.EnsureEpisode(ctx, "lib", ep)
		if err != nil {
			t.Fatal(err)
		}
		ep.Title = "Renamed"
		e2, _ := s.EnsureEpisode(ctx, "lib", ep)
		if e1 != e2 {
			t.Fatal("episode matched by title instead of number")
		}
		var n int
		s.db.QueryRow(`SELECT count(*) FROM media_items WHERE kind IN ('series','season')`).Scan(&n)
		if n != 2 {
			t.Fatalf("series+season rows = %d, want 2", n)
		}

		mtime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		if err := s.AddFile(ctx, m1, library.FileInfo{Path: "/media/m.mkv", Size: 10, MTime: mtime}); err != nil {
			t.Fatal(err)
		}
		files, err := s.Files(ctx, "lib")
		if err != nil {
			t.Fatal(err)
		}
		f := files["/media/m.mkv"]
		if f.ItemID != m1 || f.Size != 10 || !f.MTime.Equal(mtime) || f.Missing {
			t.Fatalf("file record %+v", f)
		}

		if err := s.MarkMissing(ctx, []string{f.ID}, mtime); err != nil {
			t.Fatal(err)
		}
		files, _ = s.Files(ctx, "lib")
		if !files["/media/m.mkv"].Missing {
			t.Fatal("not marked missing")
		}
		if err := s.UpdateFile(ctx, f.ID, library.FileInfo{Size: 11, MTime: mtime}); err != nil {
			t.Fatal(err)
		}
		files, _ = s.Files(ctx, "lib")
		if got := files["/media/m.mkv"]; got.Missing || got.Size != 11 {
			t.Fatalf("after update %+v", got)
		}
	})
}

// End to end: the real scanner on a real folder, persisted in each database.
func TestScannerWithDatabase(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		// macOS exposes /var as a symlink to /private/var. The scanner
		// intentionally accepts only canonical library paths, as supplied
		// by the managed-library configuration in production.
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"Dune (2021)/Dune (2021).mkv", "Show/Season 01/Show S01E01.mkv"} {
			writeFile(t, filepath.Join(root, p))
		}
		sc := library.Scanner{Store: s}
		rep, err := sc.Scan(context.Background(), library.Library{ID: "lib", Universe: "video", Paths: []string{root}})
		if err != nil || rep.Added != 2 {
			t.Fatalf("scan: %+v %v", rep, err)
		}
		rep, _ = sc.Scan(context.Background(), library.Library{ID: "lib", Universe: "video", Paths: []string{root}})
		if rep.Unchanged != 2 {
			t.Fatalf("rescan: %+v", rep)
		}
	})
}
