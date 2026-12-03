package store

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// migrationsDir is the repository's migrations/ folder (parent of sqlite/
// and postgres/).
func migrationsDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "migrations")
}

// forEachDB runs fn on a freshly migrated store holding library 'lib', once
// per available database.
func forEachDB(t *testing.T, fn func(t *testing.T, s *Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		if !slices.Contains(sql.Drivers(), DriverName) {
			t.Skip("no SQLite driver registered; see driver.go")
		}
		s, err := Open(context.Background(), Options{Dialect: SQLite, DSN: filepath.Join(t.TempDir(), "lartheca.db"), MaxConns: 1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		prepare(t, s)
		fn(t, s)
	})
	t.Run("postgres", func(t *testing.T) {
		fn(t, openPostgresTest(t))
	})
}

// openPostgresTest opens a migrated store in a schema of its own on the
// server named by LARTHECA_TEST_POSTGRES_URL, dropped when the test ends.
// Without that variable the test is skipped, or fails when
// LARTHECA_TEST_REQUIRE_POSTGRES=1 (CI).
func openPostgresTest(t *testing.T) *Store {
	t.Helper()
	base := os.Getenv("LARTHECA_TEST_POSTGRES_URL")
	if base == "" {
		if os.Getenv("LARTHECA_TEST_REQUIRE_POSTGRES") == "1" {
			t.Fatal("LARTHECA_TEST_POSTGRES_URL is required")
		}
		t.Skip("LARTHECA_TEST_POSTGRES_URL not set")
	}
	ctx := context.Background()
	admin, err := Open(ctx, Options{Dialect: Postgres, DSN: base, MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "t_" + strings.ReplaceAll(NewID(), "-", "")
	if _, err := admin.db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := Open(ctx, Options{Dialect: Postgres, DSN: base, MaxConns: 1})
		if err != nil {
			t.Error(err)
			return
		}
		defer admin.Close()
		if _, err := admin.db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	qs := u.Query()
	qs.Set("search_path", schema)
	u.RawQuery = qs.Encode()
	s, err := Open(ctx, Options{Dialect: Postgres, DSN: u.String(), MaxConns: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	prepare(t, s)
	return s
}

// prepare applies the migrations and adds library 'lib'.
func prepare(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.Migrate(context.Background(), migrationsDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO libraries(id, name, universe) VALUES ('lib', 'Films', 'video')`); err != nil {
		t.Fatal(err)
	}
}
