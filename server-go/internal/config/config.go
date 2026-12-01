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
)

// Config holds runtime settings. Secrets (API keys, signing keys) never live
// here: they are stored in the encrypted vault under ConfigDir (ADR-0010).
type Config struct {
	HTTPAddr      string
	EngineSocket  string
	StreamSocket  string // engine HTTP socket, proxied under /stream/
	ConfigDir     string
	MediaDir      string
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

	return Config{
		HTTPAddr:      get("LARTHECA_HTTP_ADDR", DefaultHTTPAddr),
		EngineSocket:  get("LARTHECA_ENGINE_SOCKET", DefaultEngineSocket),
		StreamSocket:  get("LARTHECA_ENGINE_HTTP_SOCKET", DefaultStreamSocket),
		ConfigDir:     get("LARTHECA_CONFIG_DIR", DefaultConfigDir),
		MediaDir:      get("LARTHECA_MEDIA_DIR", DefaultMediaDir),
		ShutdownGrace: grace,
	}, nil
}
