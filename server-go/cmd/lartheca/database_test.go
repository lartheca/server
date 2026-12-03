package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/lartheca/server/server-go/internal/config"
)

func TestOpenDatabaseCreatesAndMigrates(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "config") // does not exist yet
	cfg := config.Config{
		Database:      config.Database{Kind: config.KindSQLite, Path: filepath.Join(dir, "lartheca.db"), MaxConns: 1},
		MigrationsDir: filepath.Join("..", "..", "..", "migrations"),
	}
	log := slog.New(slog.DiscardHandler)

	st, err := openDatabase(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("config dir mode %o, want 700: it holds the database", perm)
	}

	// A restart applies nothing new.
	st, err = openDatabase(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	applied, err := st.Migrate(ctx, cfg.MigrationsDir)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second migration: applied %v, err %v", applied, err)
	}
}

func TestOpenDatabaseFailsWithoutMigrations(t *testing.T) {
	cfg := config.Config{
		Database:      config.Database{Kind: config.KindSQLite, Path: filepath.Join(t.TempDir(), "lartheca.db"), MaxConns: 1},
		MigrationsDir: filepath.Join(t.TempDir(), "none"),
	}
	if st, err := openDatabase(context.Background(), cfg, slog.New(slog.DiscardHandler)); err == nil {
		st.Close()
		t.Fatal("started without any migration, want an error")
	}
}
