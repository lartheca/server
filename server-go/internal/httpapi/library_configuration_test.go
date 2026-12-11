package httpapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCanonicalLibraryFolders(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	movies := filepath.Join(root, "movies")
	if err := os.Mkdir(movies, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(movies, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"movies", "movies/", movies, movies + "/"} {
		got, err := canonicalLibraryPaths(root, []string{path})
		if err != nil || len(got) != 1 || got[0] != movies {
			t.Fatalf("valid folder rejected: %q, %v, %v", path, got, err)
		}
	}
	for _, path := range []string{".", "../movies", "movies/../movies", "alias", "missing", filepath.Dir(root)} {
		if _, err := canonicalLibraryPaths(root, []string{path}); err == nil {
			t.Fatalf("unsafe folder accepted: %q", path)
		}
	}
}
