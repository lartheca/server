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

// openDatabase opens the SQLite database, creating its folder if needed, and
// applies the migrations not applied yet. The server does not start without
// an up-to-date schema.
func openDatabase(ctx context.Context, cfg config.Config, log *slog.Logger) (*store.Store, error) {
	// The folder holds the database and, later, the secrets vault (ADR-0010).
	if err := os.MkdirAll(filepath.Dir(cfg.DatabasePath), 0o700); err != nil {
		return nil, fmt.Errorf("create database folder: %w", err)
	}
	st, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", cfg.DatabasePath, err)
	}
	applied, err := st.Migrate(ctx, cfg.MigrationsDir)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	log.Info("database ready", "path", cfg.DatabasePath, "migrations_applied", applied)
	return st, nil
}
