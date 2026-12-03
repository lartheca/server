package store

// Database drivers (ADR-0006, ADR-0013). Both are pure Go: the image keeps
// CGO_ENABLED=0 and cross-compiles without a C toolchain. Each is pinned to
// its newest release that still builds with Go 1.24, the version the image
// uses.
import (
	// PostgreSQL, registered as "pgx" (postgresDriver). v5.8.0; v5.9+ need
	// Go 1.25.
	_ "github.com/jackc/pgx/v5/stdlib"
	// SQLite, registered as "sqlite" (DriverName). v1.46.1.
	_ "modernc.org/sqlite"
)
