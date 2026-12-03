package store

import (
	"context"
	"testing"
)

// A wrong migrations path must stop the server, not leave it without a schema.
func TestMigrateWithoutMigrationFilesFails(t *testing.T) {
	st := openTest(t)
	if _, err := st.Migrate(context.Background(), t.TempDir()); err == nil {
		t.Fatal("Migrate on a folder with no migration succeeded, want an error")
	}
}
