package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/lartheca/server/server-go/internal/config"
	"github.com/lartheca/server/server-go/internal/store"
)

// openDatabase opens the configured database (SQLite by default, or
// PostgreSQL) and applies the migrations not applied yet. The server does
// not start without an up-to-date schema. The PostgreSQL connection string
// holds a password: only cfg.Database.Describe() reaches logs and errors.
func openDatabase(ctx context.Context, cfg config.Config, log *slog.Logger) (*store.Store, error) {
	db := cfg.Database
	opts := store.Options{Dialect: store.SQLite, DSN: db.Path, MaxConns: 1}
	if db.Kind == config.KindPostgres {
		opts = store.Options{Dialect: store.Postgres, DSN: db.URL, MaxConns: db.MaxConns}
	} else {
		// The folder holds the database and, later, the secrets vault (ADR-0010).
		if err := os.MkdirAll(filepath.Dir(db.Path), 0o700); err != nil {
			return nil, fmt.Errorf("create database folder: %w", err)
		}
	}
	st, err := store.Open(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("open database (%s): %w", db.Describe(), err)
	}
	applied, err := st.Migrate(ctx, cfg.MigrationsDir)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("migrate database (%s): %w", db.Describe(), err)
	}
	log.Info("database ready", "database", db.Describe(), "migrations_applied", applied)
	return st, nil
}
