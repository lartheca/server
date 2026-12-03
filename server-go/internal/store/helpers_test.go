package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
