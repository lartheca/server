package store

// The SQLite driver, registered under the name "sqlite" (DriverName).
//
// modernc.org/sqlite is pure Go: the image keeps CGO_ENABLED=0 and
// cross-compiles without a C toolchain. v1.46.1 is the newest release that
// still builds with Go 1.24, the version the image uses.
import _ "modernc.org/sqlite"
