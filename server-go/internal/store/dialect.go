package store

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Dialect names a supported database. Its value is also the name of the
// migrations subfolder holding that database's schema.
type Dialect string

const (
	SQLite   Dialect = "sqlite"
	Postgres Dialect = "postgres"
)

// postgresDriver is the name pgx registers its database/sql driver under.
const postgresDriver = "pgx"

// driverName is the database/sql driver registered for each dialect
// (driver.go).
func (d Dialect) driverName() (string, error) {
	switch d {
	case SQLite:
		return DriverName, nil
	case Postgres:
		return postgresDriver, nil
	}
	return "", fmt.Errorf("store: unknown database dialect %q", d)
}

// q adapts a query written with ? placeholders to the store's database:
// PostgreSQL numbers them ($1, $2…). A ? inside a quoted string literal is
// left alone.
func (s *Store) q(query string) string {
	if s.dialect != Postgres || !strings.Contains(query, "?") {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n, inString := 0, false
	for _, r := range query {
		switch {
		case r == '\'':
			// '' inside a literal toggles twice and stays in the literal.
			inString = !inString
		case r == '?' && !inString:
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

const timeLayout = "2006-01-02T15:04:05.000Z"

// timeArg is how a time goes into a query on every database: UTC, to the
// millisecond, as ISO 8601 text. SQLite stores it as is; PostgreSQL parses it
// into timestamptz.
func timeArg(t time.Time) any { return t.UTC().Truncate(time.Millisecond).Format(timeLayout) }

// dbTime reads a time column on every database: text from SQLite,
// time.Time from PostgreSQL.
type dbTime struct{ t *time.Time }

func (d dbTime) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		*d.t = v.UTC()
		return nil
	case string:
		return d.parse(v)
	case []byte:
		return d.parse(string(v))
	}
	return fmt.Errorf("store: cannot read %T as a time", src)
}

func (d dbTime) parse(s string) error {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return fmt.Errorf("store: bad time %q: %w", s, err)
	}
	*d.t = t
	return nil
}
