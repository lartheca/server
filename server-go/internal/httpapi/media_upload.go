package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/lartheca/server/server-go/internal/library"
	"github.com/lartheca/server/server-go/internal/store"
)

const maxUploadSize int64 = 100 << 30
const maxUploadChunk int64 = 512 << 10
const maxPendingUploads = 4

type mediaUpload struct {
	ID        string `json:"id"`
	LibraryID string `json:"library_id"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	Offset    int64  `json:"offset"`
	State     string `json:"state"`
	Indexed   bool   `json:"indexed"`
	owner     string
	device    string
	root      string
	digest    string
	file      *os.File
	temp      string
	touched   time.Time
}

// EnableUploads is startup-only. The operator must explicitly permit writes.
func (s *Server) EnableUploads(enabled bool) {
	s.uploadEnabled = enabled
	s.uploads = make(map[string]*mediaUpload)
}

func validUploadName(name, kind string) bool {
	if name == "" || len(name) > 255 || name != filepath.Base(name) ||
		strings.ContainsAny(name, "/\\:") || strings.TrimSpace(name) != name ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		library.IgnoreFile(name) || !library.IsVideo(name) {
		return false
	}
	_, episode := library.ParseEpisode(name)
	return (kind == "movies" && !episode) || (kind == "series" && episode)
}

func (s *Server) uploadLibrary(r *http.Request, session store.DeviceSession, id string) (store.ManagedLibrary, error) {
	return s.store.ManagedScanLibrary(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), id, time.Now())
}

func (s *Server) createMediaUpload(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	if !s.uploadEnabled {
		writeProblem(w, 503, "Uploads disabled", "")
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	item, err := s.uploadLibrary(r, session, r.PathValue("libraryId"))
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	var in struct {
		Filename  string `json:"filename"`
		Size      int64  `json:"size"`
		SHA256    string `json:"sha256"`
		PathIndex *int   `json:"path_index"`
	}
	if !decodeAccess(w, r, &in) {
		return
	}
	digest, err := hex.DecodeString(in.SHA256)
	if err != nil || len(digest) != sha256.Size || strings.ToLower(in.SHA256) != in.SHA256 ||
		in.Size < 1 || in.Size > maxUploadSize || in.PathIndex == nil ||
		*in.PathIndex < 0 || *in.PathIndex >= len(item.Paths) || !validUploadName(in.Filename, item.MediaType) {
		writeProblem(w, 400, "Invalid upload metadata", "")
		return
	}
	s.pruneUploads()
	if len(s.uploads) >= maxPendingUploads {
		writeProblem(w, 409, "Upload capacity reached", "")
		return
	}
	paths, err := canonicalLibraryPaths(s.mediaRoot, []string{item.Paths[*in.PathIndex]})
	if err != nil {
		writeProblem(w, 503, "Upload destination unavailable", "")
		return
	}
	root := paths[0]
	if _, err := os.Lstat(filepath.Join(root, in.Filename)); !errors.Is(err, os.ErrNotExist) {
		writeProblem(w, 409, "Destination unavailable or already exists", "")
		return
	}
	id := store.NewID()
	file, err := os.OpenFile(filepath.Join(root, ".lartheca-upload-"+id+".part"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		writeProblem(w, 503, "Upload storage unavailable", "")
		return
	}
	u := &mediaUpload{ID: id, LibraryID: item.ID, Filename: in.Filename,
		Size: in.Size, State: "pending", owner: session.UserID, device: session.DeviceID,
		root: root, digest: in.SHA256, file: file, temp: file.Name(), touched: time.Now()}
	if err := s.persistUpload(u); err != nil {
		file.Close()
		_ = os.Remove(u.temp)
		writeProblem(w, 503, "Upload journal unavailable", "")
		return
	}
	s.uploads[u.ID] = u
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, u)
}

func (s *Server) pruneUploads() {
	for id, u := range s.uploads {
		if time.Since(u.touched) > 24*time.Hour {
			if u.file != nil {
				_ = u.file.Close()
				_ = os.Remove(u.temp)
			}
			_ = s.removeUploadJournal(id)
			delete(s.uploads, id)
		}
	}
}

func (s *Server) mediaUpload(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	if !s.uploadEnabled {
		writeProblem(w, 503, "Uploads disabled", "")
		return
	}
	if !s.libraryMu.TryLock() {
		writeProblem(w, 409, "Library operation in progress", "")
		return
	}
	defer s.libraryMu.Unlock()
	s.pruneUploads()
	id := r.PathValue("uploadId")
	if s.uploads[id] == nil {
		_ = s.recoverUpload(id)
	}
	u := s.uploads[id]
	if u == nil || u.owner != session.UserID || u.device != session.DeviceID {
		writeProblem(w, 404, "Upload not found", "")
		return
	}
	item, err := s.uploadLibrary(r, session, u.LibraryID)
	if err != nil {
		libraryConfigurationError(w, err)
		return
	}
	found := false
	for _, path := range item.Paths {
		if path == u.root {
			found = true
		}
	}
	if !found {
		writeProblem(w, 409, "Upload destination changed", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		writeJSON(w, 200, u)
		return
	}
	if u.State == "complete" {
		if r.Method == http.MethodPost {
			s.indexCompletedUpload(r.Context(), item, u)
			writeJSON(w, 200, u)
		} else {
			writeProblem(w, 409, "Upload already complete", "")
		}
		return
	}
	if r.Method == http.MethodDelete {
		if _, err := canonicalLibraryPaths(s.mediaRoot, []string{u.root}); err != nil {
			writeProblem(w, 503, "Upload destination unavailable", "")
			return
		}
		if err := s.removeUploadJournal(u.ID); err != nil {
			writeProblem(w, 503, "Upload journal unavailable", "")
			return
		}
		_ = u.file.Close()
		_ = os.Remove(u.temp)
		delete(s.uploads, u.ID)
		w.WriteHeader(204)
		return
	}
	if _, err := canonicalLibraryPaths(s.mediaRoot, []string{u.root}); err != nil {
		writeProblem(w, 503, "Upload destination unavailable", "")
		return
	}
	if r.Method == http.MethodPut {
		offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
		if err != nil || offset != u.Offset {
			writeProblem(w, 409, "Upload offset mismatch", "")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUploadChunk))
		if err != nil || len(body) == 0 || int64(len(body)) > u.Size-u.Offset {
			writeProblem(w, 400, "Invalid upload chunk", "")
			return
		}
		if _, err := s.uploadLibrary(r, session, u.LibraryID); err != nil {
			libraryConfigurationError(w, err)
			return
		}
		n, err := u.file.WriteAt(body, u.Offset)
		if err != nil || n != len(body) {
			_ = u.file.Truncate(u.Offset)
			writeProblem(w, 503, "Upload write failed", "")
			return
		}
		if err := u.file.Sync(); err != nil {
			_ = u.file.Truncate(u.Offset)
			writeProblem(w, 503, "Upload sync failed", "")
			return
		}
		previous := u.Offset
		u.Offset += int64(n)
		u.touched = time.Now()
		if err := s.persistUpload(u); err != nil {
			u.Offset = previous
			_ = u.file.Truncate(previous)
			writeProblem(w, 503, "Upload journal unavailable", "")
			return
		}
		writeJSON(w, 200, u)
		return
	}
	if u.Offset != u.Size {
		writeProblem(w, 409, "Upload incomplete", "")
		return
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(u.file, 0, u.Size)); err != nil {
		writeProblem(w, 503, "Upload verification failed", "")
		return
	}
	if hex.EncodeToString(hash.Sum(nil)) != u.digest {
		writeProblem(w, 409, "Upload checksum mismatch", "")
		return
	}
	if err := u.file.Sync(); err != nil {
		writeProblem(w, 503, "Upload sync failed", "")
		return
	}
	if _, err := s.uploadLibrary(r, session, u.LibraryID); err != nil {
		libraryConfigurationError(w, err)
		return
	}
	info, err := os.Lstat(u.temp)
	opened, openErr := u.file.Stat()
	if err != nil || openErr != nil || !info.Mode().IsRegular() || !os.SameFile(info, opened) || info.Size() != u.Size {
		writeProblem(w, 409, "Upload storage changed", "")
		return
	}
	// Link is atomic and never replaces an existing destination.
	if err := os.Link(u.temp, filepath.Join(u.root, u.Filename)); err != nil {
		writeProblem(w, 409, "Cannot publish upload without overwriting", "")
		return
	}
	u.State = "complete"
	u.touched = time.Now()
	if err := s.persistUpload(u); err != nil {
		_ = u.file.Close()
		delete(s.uploads, u.ID)
		writeProblem(w, 503, "Upload published; retry status recovery", "")
		return
	}
	_ = u.file.Close()
	_ = os.Remove(u.temp)
	u.file = nil
	s.indexCompletedUpload(r.Context(), item, u)
	writeJSON(w, 200, u)
}

func (s *Server) indexCompletedUpload(ctx context.Context, item store.ManagedLibrary, u *mediaUpload) {
	if u.Indexed || u.State != "complete" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	scanner := library.Scanner{Store: s.store, Log: s.log}
	_, err := scanner.Import(ctx, library.Library{
		ID: item.ID, Universe: item.Universe, MediaType: item.MediaType,
		Paths: item.Paths, MediaRoot: s.mediaRoot,
	}, u.root, filepath.Join(u.root, u.Filename))
	if err != nil {
		if s.log != nil {
			s.log.Warn("upload indexing pending", "upload", u.ID)
		}
		return
	}
	u.Indexed = true
	if err := s.persistUpload(u); err != nil {
		u.Indexed = false
	}
}
