// Package config loads server settings from the environment.
package config

import (
	"fmt"
	"os"
	"time"
)

const (
	DefaultHTTPAddr     = ":7700"
	DefaultEngineSocket = "/run/lartheca/engine.sock"
	DefaultStreamSocket = "/run/lartheca/stream.sock"
	DefaultConfigDir    = "/config"
	DefaultMediaDir     = "/media"
	// Where the image installs migrations/ (see Dockerfile).
	DefaultMigrationsDir = "/usr/share/lartheca/migrations"
)

// Config holds runtime settings. Secrets (API keys, signing keys) never live
// here: they are stored in the encrypted vault under ConfigDir (ADR-0010).
type Config struct {
	HTTPAddr      string
	EngineSocket  string
	StreamSocket  string // engine HTTP socket, proxied under /stream/
	ConfigDir     string
	MediaDir      string
	Database      Database
	MigrationsDir string
	ShutdownGrace time.Duration
}

// FromEnv reads LARTHECA_* variables, falling back to defaults.
func FromEnv() (Config, error) {
	return fromLookup(os.LookupEnv)
}

func fromLookup(lookup func(string) (string, bool)) (Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok && v != "" {
			return v
		}
		return def
	}

	grace, err := time.ParseDuration(get("LARTHECA_SHUTDOWN_GRACE", "10s"))
	if err != nil {
		return Config{}, fmt.Errorf("LARTHECA_SHUTDOWN_GRACE: %w", err)
	}

	configDir := get("LARTHECA_CONFIG_DIR", DefaultConfigDir)
	db, err := ParseDatabase(get("LARTHECA_DATABASE_URL", ""), get("LARTHECA_DATABASE_MAX_CONNS", ""), configDir)
	if err != nil {
		return Config{}, err
	}
	return Config{
		HTTPAddr:      get("LARTHECA_HTTP_ADDR", DefaultHTTPAddr),
		EngineSocket:  get("LARTHECA_ENGINE_SOCKET", DefaultEngineSocket),
		StreamSocket:  get("LARTHECA_ENGINE_HTTP_SOCKET", DefaultStreamSocket),
		ConfigDir:     configDir,
		MediaDir:      get("LARTHECA_MEDIA_DIR", DefaultMediaDir),
		Database:      db,
		MigrationsDir: get("LARTHECA_MIGRATIONS_DIR", DefaultMigrationsDir),
		ShutdownGrace: grace,
	}, nil
}
