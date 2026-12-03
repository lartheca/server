package config

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

// DatabaseKind names a supported database (ADR-0013).
type DatabaseKind string

const (
	KindSQLite   DatabaseKind = "sqlite"
	KindPostgres DatabaseKind = "postgres"
)

// DefaultPostgresMaxConns is the PostgreSQL pool size when
// LARTHECA_DATABASE_MAX_CONNS is not set. SQLite always uses one connection.
const DefaultPostgresMaxConns = 10

// Database says where the data lives. URL holds the PostgreSQL connection
// string, password included: never log it nor put it in an error, use
// Describe instead.
type Database struct {
	Kind     DatabaseKind
	Path     string // SQLite file
	URL      string // PostgreSQL connection string (secret)
	MaxConns int
}

// ParseDatabase reads LARTHECA_DATABASE_URL (rawURL) and
// LARTHECA_DATABASE_MAX_CONNS (maxConns):
//   - empty: SQLite file lartheca.db in configDir;
//   - sqlite:/absolute/path.db: SQLite file there;
//   - postgres://… or postgresql://…: PostgreSQL.
//
// Anything else is an error. Errors never repeat the value, which may hold a
// password.
func ParseDatabase(rawURL, maxConns, configDir string) (Database, error) {
	if rawURL == "" {
		return Database{Kind: KindSQLite, Path: filepath.Join(configDir, "lartheca.db"), MaxConns: 1}, nil
	}
	if path, ok := strings.CutPrefix(rawURL, "sqlite:"); ok {
		if path == "" {
			return Database{}, errors.New("LARTHECA_DATABASE_URL: sqlite: needs a file path, as in sqlite:/data/lartheca.db")
		}
		if !filepath.IsAbs(path) {
			return Database{}, errors.New("LARTHECA_DATABASE_URL: the sqlite: path must be absolute, as in sqlite:/data/lartheca.db")
		}
		return Database{Kind: KindSQLite, Path: filepath.Clean(path), MaxConns: 1}, nil
	}
	if strings.HasPrefix(rawURL, "postgres://") || strings.HasPrefix(rawURL, "postgresql://") {
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" || (u.Port() != "" && !isPort(u.Port())) {
			return Database{}, errors.New("LARTHECA_DATABASE_URL: invalid PostgreSQL URL, expected postgres://user:password@host:5432/database")
		}
		n := DefaultPostgresMaxConns
		if maxConns != "" {
			n, err = strconv.Atoi(maxConns)
			if err != nil || n < 1 {
				return Database{}, fmt.Errorf("LARTHECA_DATABASE_MAX_CONNS: want a positive whole number, got %q", maxConns)
			}
		}
		return Database{Kind: KindPostgres, URL: rawURL, MaxConns: n}, nil
	}
	return Database{}, errors.New("LARTHECA_DATABASE_URL: unsupported value, use empty (SQLite in the config folder), sqlite:/absolute/path.db or postgres://…")
}

func isPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n < 65536
}

// Describe names the database for logs: its kind and host, or its file.
// It never contains a user name or password.
func (d Database) Describe() string {
	if d.Kind == KindSQLite {
		return "sqlite " + d.Path
	}
	u, err := url.Parse(d.URL)
	if err != nil {
		return string(d.Kind)
	}
	return string(d.Kind) + " " + u.Host + u.Path
}
