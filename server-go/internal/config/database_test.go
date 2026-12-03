package config

import (
	"strings"
	"testing"
)

func TestParseDatabase(t *testing.T) {
	ok := []struct {
		raw, max string
		want     Database
	}{
		{"", "", Database{Kind: KindSQLite, Path: "/config/lartheca.db", MaxConns: 1}},
		{"sqlite:/data/l.db", "", Database{Kind: KindSQLite, Path: "/data/l.db", MaxConns: 1}},
		{"sqlite:/data/l.db", "25", Database{Kind: KindSQLite, Path: "/data/l.db", MaxConns: 1}},
		{"postgres://u:secret@db:5432/lartheca", "", Database{Kind: KindPostgres, URL: "postgres://u:secret@db:5432/lartheca", MaxConns: 10}},
		{"postgresql://u@db/lartheca?sslmode=disable", "25", Database{Kind: KindPostgres, URL: "postgresql://u@db/lartheca?sslmode=disable", MaxConns: 25}},
	}
	for _, c := range ok {
		got, err := ParseDatabase(c.raw, c.max, "/config")
		if err != nil || got != c.want {
			t.Errorf("ParseDatabase(%q, %q) = %+v, %v; want %+v", c.raw, c.max, got, err, c.want)
		}
	}

	bad := []struct{ raw, max, mention string }{
		{"sqlite:relative.db", "", "absolute"},
		{"sqlite:", "", "LARTHECA_DATABASE_URL"},
		{"postgres://db/x", "0", "LARTHECA_DATABASE_MAX_CONNS"},
		{"postgres://db/x", "-1", "LARTHECA_DATABASE_MAX_CONNS"},
		{"postgres://db/x", "abc", "LARTHECA_DATABASE_MAX_CONNS"},
		{"mysql://u:secret@db/x", "", "LARTHECA_DATABASE_URL"},
		{"/config/l.db", "", "LARTHECA_DATABASE_URL"},
		{"postgres:/nohost", "", "LARTHECA_DATABASE_URL"},
		{"postgres://u:secret@db:notaport/x", "", "LARTHECA_DATABASE_URL"},
	}
	for _, c := range bad {
		_, err := ParseDatabase(c.raw, c.max, "/config")
		if err == nil {
			t.Errorf("ParseDatabase(%q, %q): no error", c.raw, c.max)
			continue
		}
		if !strings.Contains(err.Error(), c.mention) {
			t.Errorf("ParseDatabase(%q, %q) error %q does not mention %q", c.raw, c.max, err, c.mention)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("ParseDatabase(%q) error leaks the password: %q", c.raw, err)
		}
	}
}

func TestDescribeHidesCredentials(t *testing.T) {
	d, err := ParseDatabase("postgres://u:secret@db:5432/lartheca", "", "/config")
	if err != nil {
		t.Fatal(err)
	}
	got := d.Describe()
	if got != "postgres db:5432/lartheca" {
		t.Fatalf("Describe() = %q", got)
	}
	if strings.Contains(got, "secret") || strings.Contains(got, "u@") {
		t.Fatalf("Describe() leaks credentials: %q", got)
	}
	if got := (Database{Kind: KindSQLite, Path: "/config/lartheca.db"}).Describe(); got != "sqlite /config/lartheca.db" {
		t.Fatalf("sqlite Describe() = %q", got)
	}
}

func TestInvalidDatabaseURLFailsConfig(t *testing.T) {
	_, err := fromLookup(lookupFrom(map[string]string{"LARTHECA_DATABASE_URL": "mysql://db/x"}))
	if err == nil || !strings.Contains(err.Error(), "LARTHECA_DATABASE_URL") {
		t.Fatalf("err = %v", err)
	}
}
