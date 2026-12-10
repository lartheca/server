package httpapi

import (
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lartheca/server/server-go/internal/store"
)

func (s *Server) editManagedLibrary(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	id := r.PathValue("libraryId")
	if !accountCursor.MatchString(id) {
		libraryConfigurationError(w, store.ErrLibraryInvalid)
		return
	}
	// Authenticate the administrator before examining filesystem paths.
	if _, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, "tmdb", time.Now()); err != nil {
		libraryConfigurationError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.store.DeleteEmptyManagedLibrary(r.Context(), session, unlock, id, time.Now()); err != nil {
			libraryConfigurationError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	var in struct {
		Name  string   `json:"name"`
		Paths []string `json:"paths"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 ||
		strings.IndexFunc(in.Name, unicode.IsControl) >= 0 {
		libraryConfigurationError(w, store.ErrLibraryInvalid)
		return
	}
	paths, err := canonicalLibraryPaths(s.mediaRoot, in.Paths)
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	if err := s.store.UpdateManagedLibrary(r.Context(), session, unlock, id, in.Name, paths, time.Now()); err != nil {
		libraryConfigurationError(w, err)
		return
	}
	w.WriteHeader(204)
}
