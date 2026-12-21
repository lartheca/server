package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A wrong migrations path must stop the server, not leave it without a schema.
func TestMigrateWithoutMigrationFilesFails(t *testing.T) {
	forEachDB(t, func(t *testing.T, st *Store) {
		if _, err := st.Migrate(context.Background(), t.TempDir()); err == nil {
			t.Fatal("Migrate on a folder with no migration succeeded, want an error")
		}
	})
}

// LARTHECA_MIGRATIONS_DIR still pointing at the old flat layout must fail
// with a message naming the missing folder.
func TestMigrateWithoutDialectFolderFails(t *testing.T) {
	forEachDB(t, func(t *testing.T, st *Store) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "0001_x.sql"), []byte("SELECT 1;"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := st.Migrate(context.Background(), dir)
		if err == nil || !strings.Contains(err.Error(), string(st.Dialect())) {
			t.Fatalf("err = %v, want one naming the %s folder", err, st.Dialect())
		}
	})
}

// An installation made before migrations moved to sqlite/ has 0001_init
// recorded under the same version: upgrading must apply only new migrations.
func TestMovedInitMigrationIsNotReapplied(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lartheca.db")
	init, err := os.ReadFile(filepath.Join(migrationsDir(), "sqlite", "0001_init.sql"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open(DriverName, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(init),
		// schema_migrations as created by the 0.x releases.
		`CREATE TABLE schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')))`,
		`INSERT INTO schema_migrations(version) VALUES ('0001_init')`,
		`INSERT INTO libraries(id, name, universe) VALUES ('kept', 'Films', 'video')`,
	} {
		if _, err := old.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	s, err := Open(ctx, Options{Dialect: SQLite, DSN: path, MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	applied, err := s.Migrate(ctx, migrationsDir())
	if err != nil || !slices.Equal(applied, []string{"0002_access", "0003_appearance", "0004_appearance_assets", "0005_library_configuration", "0006_profile_language", "0007_profile_media_flags", "0008_profile_home_preferences", "0009_private_grants", "0010_saved_movies", "0011_private_unlocks"}) {
		t.Fatalf("applied=%v err=%v, want migrations 0002 through 0011", applied, err)
	}
	applied, err = s.Migrate(ctx, migrationsDir())
	if err != nil || len(applied) != 0 {
		t.Fatalf("second migration: applied=%v err=%v, want nothing applied", applied, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM libraries WHERE id = 'kept'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("library row lost: n=%d err=%v", n, err)
	}
}
