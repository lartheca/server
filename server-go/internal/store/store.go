// Package store is the persistence layer of server-go: SQLite by default,
// PostgreSQL as an option (ADR-0006, ADR-0013).
//
// It is written against database/sql only; drivers are registered in
// driver.go. One set of hand-written queries serves both databases:
//   - write ? placeholders and pass every query through s.q;
//   - pass booleans and times as parameters (times through timeArg, read
//     back with dbTime), never as 1/0 or strftime/now() in the SQL;
//   - compare nullable values with IS NOT DISTINCT FROM ?;
//   - look up usernames with lower(username) = lower(?): SQLite compares
//     them without case (COLLATE NOCASE), PostgreSQL only through the
//     users_username_lower index.
//
// Store tests run on every available database (forEachDB).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DriverName is the database/sql driver used for SQLite.
const DriverName = "sqlite"

// ErrNoDriver means the dialect's driver is not compiled in (see driver.go).
var ErrNoDriver = errors.New("store: database driver not registered (see internal/store/driver.go)")

// Store wraps the database handle.
type Store struct {
	db      *sql.DB
	dialect Dialect
}

// Options says which database Open connects to.
type Options struct {
	Dialect Dialect
	// DSN is the SQLite file path, or the PostgreSQL connection string
	// (secret: never logged nor put in an error).
	DSN      string
	MaxConns int // PostgreSQL pool size; SQLite always uses one connection
}

// Open connects to the database. A SQLite file is created if missing and
// configured for WAL mode.
func Open(ctx context.Context, o Options) (*Store, error) {
	driver, err := o.Dialect.driverName()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(sql.Drivers(), driver) {
		return nil, ErrNoDriver
	}
	if o.Dialect == Postgres {
		return openPostgres(ctx, driver, o)
	}
	db, err := sql.Open(driver, o.DSN)
	if err != nil {
		return nil, err
	}
	// One writer at a time is the SQLite model; readers run concurrently in WAL.
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA synchronous = NORMAL",
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	return &Store{db: db, dialect: SQLite}, nil
}

// postgresConnectTimeout bounds the first connection, so an unreachable
// server stops startup quickly instead of hanging.
const postgresConnectTimeout = 10 * time.Second

func openPostgres(ctx context.Context, driver string, o Options) (*Store, error) {
	db, err := sql.Open(driver, o.DSN)
	if err != nil {
		// pgx parses the DSN here: its message may quote it.
		return nil, errors.New("store: invalid PostgreSQL connection string")
	}
	db.SetMaxOpenConns(max(o.MaxConns, 1))
	db.SetMaxIdleConns(max(o.MaxConns, 1))
	ctx, cancel := context.WithTimeout(ctx, postgresConnectTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: connect to PostgreSQL: %w", redactErr(err, o.DSN))
	}
	return &Store{db: db, dialect: Postgres}, nil
}

// redactErr keeps a driver error's details but masks the password wherever
// it appears (it may equal the user or database name, which pgx quotes).
// A message repeating the whole connection string is replaced.
func redactErr(err error, dsn string) error {
	msg := err.Error()
	if strings.Contains(msg, dsn) {
		return errors.New("connection failed (details hidden: they contained the connection string)")
	}
	if u, perr := url.Parse(dsn); perr == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" && strings.Contains(msg, pw) {
			return errors.New(strings.ReplaceAll(msg, pw, "xxxxx"))
		}
	}
	return err
}

// FromDB wraps an existing handle (tests, tools).
func FromDB(db *sql.DB, d Dialect) *Store { return &Store{db: db, dialect: d} }

// Dialect is the database the store talks to.
func (s *Store) Dialect() Dialect { return s.dialect }

func (s *Store) Close() error { return s.db.Close() }

// Migrate applies, in order, every NNNN_*.sql file of the dialect's
// subfolder of dir (dir/sqlite or dir/postgres) that has not been applied
// yet. Each file runs in its own transaction. Applied migrations are never
// re-run or edited (CLAUDE.md).
func (s *Store) Migrate(ctx context.Context, dir string) (applied []string, err error) {
	// No column default: SQLite and PostgreSQL spell "now" differently.
	// Databases created before 0.x keep their table, which has one.
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return nil, err
	}
	dir = filepath.Join(dir, string(s.dialect))

	files, err := filepath.Glob(filepath.Join(dir, "[0-9][0-9][0-9][0-9]_*.sql"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no migration found in %s", dir)
	}
	slices.Sort(files)

	for _, f := range files {
		version := strings.TrimSuffix(filepath.Base(f), ".sql")
		var n int
		if err := s.db.QueryRowContext(ctx, s.q(`SELECT count(*) FROM schema_migrations WHERE version = ?`), version).Scan(&n); err != nil {
			return applied, err
		}
		if n > 0 {
			continue
		}
		body, err := os.ReadFile(f)
		if err != nil {
			return applied, err
		}
		if err := s.inTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, s.q(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`), version, timeArg(time.Now()))
			return err
		}); err != nil {
			return applied, fmt.Errorf("migration %s: %w", version, err)
		}
		applied = append(applied, version)
	}
	return applied, nil
}

func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// NewID returns a UUIDv7: time-ordered, so new rows sort after old ones.
func NewID() string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixMilli())<<16)
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	b[6] = (b[6] & 0x0f) | 0x70 // version 7
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 9562 variant
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
