package store

// The SQLite driver is registered here, under the name "sqlite" (DriverName).
//
// Not added yet: the module proxy was unreachable when this package was
// written. Recommended driver: modernc.org/sqlite (pure Go, so the image keeps
// CGO_ENABLED=0 and cross-compiles without a C toolchain). To enable:
//
//	cd server-go && go get modernc.org/sqlite
//
// then uncomment the import below. The store tests stop skipping once it is in.
//
// import _ "modernc.org/sqlite"
