package store

import (
	"database/sql"
	"slices"
	"testing"
)

// Without a driver the store cannot open a database and its tests skip, so a
// missing driver must fail loudly here.
func TestSQLiteDriverIsRegistered(t *testing.T) {
	if !slices.Contains(sql.Drivers(), DriverName) {
		t.Fatalf("no %q database/sql driver registered (see driver.go)", DriverName)
	}
}

func TestPostgresDriverIsRegistered(t *testing.T) {
	if !slices.Contains(sql.Drivers(), postgresDriver) {
		t.Fatalf("no %q database/sql driver registered (see driver.go)", postgresDriver)
	}
}
