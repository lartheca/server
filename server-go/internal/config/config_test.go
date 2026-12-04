package config

import (
	"testing"
	"time"
)

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaults(t *testing.T) {
	c, err := fromLookup(lookupFrom(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != DefaultHTTPAddr || c.EngineSocket != DefaultEngineSocket || c.ShutdownGrace != 10*time.Second {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.APISocket != "/run/lartheca/api.sock" || c.HTTPAddr != "127.0.0.1:7700" {
		t.Fatalf("APISocket %q, HTTPAddr %q", c.APISocket, c.HTTPAddr)
	}
}

func TestAPISocketOverride(t *testing.T) {
	c, err := fromLookup(lookupFrom(map[string]string{"LARTHECA_API_SOCKET": "/tmp/api.sock"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.APISocket != "/tmp/api.sock" {
		t.Fatalf("APISocket %q", c.APISocket)
	}
}

func TestOverrides(t *testing.T) {
	c, err := fromLookup(lookupFrom(map[string]string{
		"LARTHECA_HTTP_ADDR":      "127.0.0.1:9000",
		"LARTHECA_SHUTDOWN_GRACE": "3s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != "127.0.0.1:9000" || c.ShutdownGrace != 3*time.Second {
		t.Fatalf("overrides not applied: %+v", c)
	}
}

func TestInvalidGrace(t *testing.T) {
	if _, err := fromLookup(lookupFrom(map[string]string{"LARTHECA_SHUTDOWN_GRACE": "soon"})); err == nil {
		t.Fatal("expected an error")
	}
}

func TestDatabaseSettings(t *testing.T) {
	c, err := fromLookup(lookupFrom(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Database.Path != "/config/lartheca.db" || c.MigrationsDir != DefaultMigrationsDir {
		t.Fatalf("defaults: db %q, migrations %q", c.Database.Path, c.MigrationsDir)
	}

	c, err = fromLookup(lookupFrom(map[string]string{
		"LARTHECA_CONFIG_DIR":     "/data",
		"LARTHECA_MIGRATIONS_DIR": "/src/migrations",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Database.Path != "/data/lartheca.db" || c.MigrationsDir != "/src/migrations" {
		t.Fatalf("overrides: db %q, migrations %q", c.Database.Path, c.MigrationsDir)
	}
}
