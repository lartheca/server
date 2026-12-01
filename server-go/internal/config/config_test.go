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
