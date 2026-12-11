package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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

// The PostgreSQL URL carries a password: a failed start must not print it.
func TestOpenDatabaseErrorHidesPassword(t *testing.T) {
	var logs bytes.Buffer
	cfg := config.Config{
		Database:      config.Database{Kind: config.KindPostgres, URL: "postgres://u:hunter2@127.0.0.1:1/x?connect_timeout=1", MaxConns: 10},
		MigrationsDir: filepath.Join("..", "..", "..", "migrations"),
	}
	st, err := openDatabase(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err == nil {
		st.Close()
		t.Fatal("opened a database on a closed port")
	}
	for _, out := range []string{err.Error(), logs.String()} {
		if strings.Contains(out, "hunter2") || strings.Contains(out, "u:") {
			t.Fatalf("output leaks credentials: %q", out)
		}
	}
	if !strings.Contains(err.Error(), "postgres 127.0.0.1:1/x") {
		t.Errorf("error %q does not name the database", err)
	}
}

func TestOpenDatabaseLogsKindOnly(t *testing.T) {
	var logs bytes.Buffer
	path := filepath.Join(t.TempDir(), "lartheca.db")
	cfg := config.Config{
		Database:      config.Database{Kind: config.KindSQLite, Path: path, MaxConns: 1},
		MigrationsDir: filepath.Join("..", "..", "..", "migrations"),
	}
	st, err := openDatabase(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	line := logs.String()
	if !strings.Contains(line, `database="sqlite `+path+`"`) || !strings.Contains(line, `migrations_applied="[0001_init 0002_access 0003_appearance 0004_appearance_assets]"`) {
		t.Fatalf("log line %q", line)
	}
}
