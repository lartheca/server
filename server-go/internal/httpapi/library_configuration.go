package httpapi

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/store"
)

// EnableMediaRoot configures the same media mount used by the Rust engine.
func (s *Server) EnableMediaRoot(root string) {
	s.mediaRoot = root
}

// canonicalLibraryPaths rejects non-directory roots and symlink aliases.
// The scanner and engine must also enforce confinement when accessing files.
func canonicalLibraryPaths(root string, paths []string) ([]string, error) {
	if root == "" || len(paths) < 1 || len(paths) > 16 {
		return nil, store.ErrLibraryInvalid
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(base) {
		return nil, store.ErrLibraryInvalid
	}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" || len(path) > 1024 || strings.IndexFunc(path, unicode.IsControl) >= 0 {
			return nil, store.ErrLibraryInvalid
		}
		// Accept a root-relative folder (e.g. movies) and a harmless trailing
		// slash. Reject traversal explicitly before cleaning the path.
		for _, part := range strings.Split(path, string(filepath.Separator)) {
			if part == ".." {
				return nil, store.ErrLibraryInvalid
			}
		}
		if !filepath.IsAbs(path) {
			if !filepath.IsLocal(path) {
				return nil, store.ErrLibraryInvalid
			}
			path = filepath.Join(base, path)
		}
		path = filepath.Clean(path)
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil || canonical != path {
			return nil, store.ErrLibraryInvalid
		}
		rel, err := filepath.Rel(base, canonical)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return nil, store.ErrLibraryInvalid
		}
		info, err := os.Stat(canonical)
		if err != nil || !info.IsDir() {
			return nil, store.ErrLibraryInvalid
		}
		out = append(out, canonical)
	}
	return out, nil
}

func (s *Server) managedLibraries(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	if r.Method == http.MethodGet {
		items, err := s.store.ListManagedLibraries(r.Context(), session, unlock, time.Now())
		if err != nil {
			libraryConfigurationError(w, err)
			return
		}
		writeJSON(w, 200, items)
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	// Check administrator authority before touching the filesystem.
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, "tmdb", time.Now()); err != nil {
		libraryConfigurationError(w, err)
		return
	}
	var in struct {
		Name       string   `json:"name"`
		MediaType  string   `json:"media_type"`
		Paths      []string `json:"paths"`
		Enabled    *bool    `json:"enabled"`
		Restricted bool     `json:"is_restricted,omitempty"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 ||
		strings.IndexFunc(in.Name, unicode.IsControl) >= 0 ||
		in.Enabled == nil || (in.MediaType != "private" && store.LibraryUniverse(in.MediaType) == "") {
		libraryConfigurationError(w, store.ErrLibraryInvalid)
		return
	}
	paths, err := canonicalLibraryPaths(s.mediaRoot, in.Paths)
	if err != nil {
		writeProblem(w, 400, "Invalid library folders", "Use an existing directory inside the configured server media root, without symbolic links.")
		return
	}
	result, err := s.store.CreateManagedLibraryWithRestriction(r.Context(), session, unlock, in.Name, in.MediaType, paths, *in.Enabled, in.Restricted, time.Now())
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	writeJSON(w, 201, result)
}

func (s *Server) setLibraryEnabled(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	id := r.PathValue("libraryId")
	if in.Enabled == nil || !accountCursor.MatchString(id) {
		libraryConfigurationError(w, store.ErrLibraryInvalid)
		return
	}
	err := s.store.SetLibraryEnabled(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), id, *in.Enabled, time.Now())
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	w.WriteHeader(204)
}

func libraryConfigurationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Administrator authorization required", "")
	case errors.Is(err, store.ErrLibraryInvalid):
		writeProblem(w, 400, "Invalid library configuration", "")
	case errors.Is(err, store.ErrLibraryConflict):
		writeProblem(w, 409, "Library paths overlap", "")
	case errors.Is(err, store.ErrLibraryNotFound):
		writeProblem(w, 404, "Library not found or unsupported", "")
	default:
		writeProblem(w, 500, "Library operation failed", "")
	}
}

func (s *Server) deleteEmptyLibrary(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	id := r.PathValue("libraryId")
	if !accountCursor.MatchString(id) {
		libraryConfigurationError(w, store.ErrLibraryInvalid)
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	items, err := s.store.ListManagedLibraries(r.Context(), session, unlock, time.Now())
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if item.Restricted {
			// A reserved root must not accidentally become eligible for
			// ordinary indexing while it still contains private files.
			paths, err := canonicalLibraryPaths(s.mediaRoot, item.Paths)
			if err != nil {
				libraryConfigurationError(w, err)
				return
			}
			for _, path := range paths {
				entries, err := os.ReadDir(path)
				if err != nil || len(entries) != 0 {
					writeProblem(w, 409, "Reserved folder is not empty", "")
					return
				}
			}
		}
		if err := s.store.DeleteEmptyLibrary(r.Context(), session, unlock, id, time.Now()); err != nil {
			libraryConfigurationError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	libraryConfigurationError(w, store.ErrLibraryNotFound)
}
