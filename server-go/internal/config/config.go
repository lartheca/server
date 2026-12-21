// Package config loads server settings from the environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

const (
	DefaultHTTPAddr     = "127.0.0.1:7700" // local health check only
	DefaultEngineSocket = "/run/lartheca/engine.sock"
	DefaultAPISocket    = "/run/lartheca/api.sock" // behind the engine's iroh gateway
	DefaultConfigDir    = "/config"
	DefaultMediaDir     = "/media"
	// Where the image installs migrations/ (see Dockerfile).
	DefaultMigrationsDir = "/usr/share/lartheca/migrations"
)

// Config holds runtime settings. Secrets (API keys, signing keys) never live
// here: they are stored in the encrypted vault under ConfigDir (ADR-0010).
type Config struct {
	HTTPAddr       string
	EngineSocket   string
	APISocket      string
	ConfigDir      string
	MediaDir       string
	UploadsEnabled bool
	Database       Database
	MigrationsDir  string
	ShutdownGrace  time.Duration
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
	uploads, err := strconv.ParseBool(get("LARTHECA_UPLOADS_ENABLED", "false"))
	if err != nil {
		return Config{}, fmt.Errorf("LARTHECA_UPLOADS_ENABLED: invalid boolean")
	}
	return Config{
		UploadsEnabled: uploads,
		HTTPAddr:       get("LARTHECA_HTTP_ADDR", DefaultHTTPAddr),
		EngineSocket:   get("LARTHECA_ENGINE_SOCKET", DefaultEngineSocket),
		APISocket:      get("LARTHECA_API_SOCKET", DefaultAPISocket),
		ConfigDir:      configDir,
		MediaDir:       get("LARTHECA_MEDIA_DIR", DefaultMediaDir),
		Database:       db,
		MigrationsDir:  get("LARTHECA_MIGRATIONS_DIR", DefaultMigrationsDir),
		ShutdownGrace:  grace,
	}, nil
}
