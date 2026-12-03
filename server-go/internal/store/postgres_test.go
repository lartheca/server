package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lartheca/server/server-go/internal/library"
)

// Usernames are unique whatever their case, as COLLATE NOCASE does on SQLite.
func TestUsernameUniqueIgnoresCase(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		insert := s.q(`INSERT INTO users(id, username, display_name, password_hash) VALUES (?, ?, ?, ?)`)
		if _, err := s.db.Exec(insert, NewID(), "Alice", "Alice", "x"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(insert, NewID(), "alice", "alice", "x"); err == nil {
			t.Fatal("second user differing only by case was accepted")
		}
	})
}

// The scanner compares mtimes: they must read back identical on every
// database, truncated to the millisecond.
func TestFileMTimeRoundTrip(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		id, err := s.EnsureMovie(ctx, "lib", library.Movie{Title: "Dune", Year: 2021})
		if err != nil {
			t.Fatal(err)
		}
		mtime := time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.UTC)
		if err := s.AddFile(ctx, id, library.FileInfo{Path: "/media/d.mkv", Size: 5 << 30, MTime: mtime}); err != nil {
			t.Fatal(err)
		}
		files, err := s.Files(ctx, "lib")
		if err != nil {
			t.Fatal(err)
		}
		got := files["/media/d.mkv"]
		want := time.Date(2026, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
		if !got.MTime.Equal(want) || got.Size != 5<<30 {
			t.Fatalf("read back mtime %v size %d, want %v and %d", got.MTime, got.Size, want, int64(5<<30))
		}
	})
}

// Both databases must carry the same migration versions.
func TestMigrationFoldersMatch(t *testing.T) {
	names := func(d Dialect) []string {
		files, err := filepath.Glob(filepath.Join(migrationsDir(), string(d), "*.sql"))
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range files {
			files[i] = filepath.Base(f)
		}
		slices.Sort(files)
		return files
	}
	lite, pg := names(SQLite), names(Postgres)
	if len(lite) == 0 || !slices.Equal(lite, pg) {
		t.Fatalf("sqlite %v, postgres %v", lite, pg)
	}
}

// A database that cannot be reached stops the server quickly, with an error
// that does not repeat the connection string.
func TestOpenPostgresUnreachableFailsFast(t *testing.T) {
	start := time.Now()
	_, err := Open(context.Background(), Options{Dialect: Postgres, DSN: "postgres://u:hunter2@127.0.0.1:1/x?connect_timeout=2", MaxConns: 2})
	if err == nil {
		t.Fatal("Open succeeded on a closed port")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Open took %v", d)
	}
	if s := err.Error(); strings.Contains(s, "hunter2") || strings.Contains(s, "u:") {
		t.Fatalf("error leaks the connection string: %q", s)
	}
}

// Homelab setups often reuse one word for user, password and database. The
// error must still say why the connection failed, with the password masked.
func TestOpenPostgresErrorKeepsDetailsWhenPasswordIsCommon(t *testing.T) {
	_, err := Open(context.Background(), Options{Dialect: Postgres, DSN: "postgres://lartheca:lartheca@127.0.0.1:1/lartheca?connect_timeout=2", MaxConns: 1})
	if err == nil {
		t.Fatal("Open succeeded on a closed port")
	}
	msg := err.Error()
	if strings.Contains(msg, "details hidden") || !strings.Contains(msg, "127.0.0.1:1") {
		t.Fatalf("error lost its details: %q", msg)
	}
	if strings.Contains(msg, "lartheca:lartheca") {
		t.Fatalf("error leaks the password: %q", msg)
	}
}

func TestRedactErrMasksPassword(t *testing.T) {
	err := redactErr(errors.New("failed to connect to `user=s3cret database=x`: refused"), "postgres://s3cret:s3cret@h/x")
	if got := err.Error(); strings.Contains(got, "s3cret") || !strings.Contains(got, "refused") {
		t.Fatalf("redactErr = %q", got)
	}
	err = redactErr(errors.New("cannot parse postgres://u:pw@h/x"), "postgres://u:pw@h/x")
	if strings.Contains(err.Error(), "pw") {
		t.Fatalf("redactErr kept the DSN: %q", err)
	}
}
