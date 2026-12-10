package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

// The journal lives in the private configuration volume, never in the catalogue.
// Acknowledged offsets are written only after the media file has been synced.
type uploadRecord struct {
	ID        string    `json:"id"`
	LibraryID string    `json:"library_id"`
	Filename  string    `json:"filename"`
	Size      int64     `json:"size"`
	Offset    int64     `json:"offset"`
	State     string    `json:"state"`
	Indexed   bool      `json:"indexed"`
	Owner     string    `json:"owner"`
	Device    string    `json:"device"`
	Root      string    `json:"root"`
	Digest    string    `json:"digest"`
	Temp      string    `json:"temp"`
	Touched   time.Time `json:"touched"`
}

func (s *Server) InitUploadJournal(configDir string) error {
	if !s.uploadEnabled {
		return nil
	}
	s.uploadJournal = filepath.Join(configDir, "uploads")
	if err := os.MkdirAll(s.uploadJournal, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.uploadJournal)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := entry.Name()[:len(entry.Name())-5]
		if !accountCursor.MatchString(id) {
			continue
		}
		if err := s.recoverUpload(id); err != nil {
			// Preserve the journal on temporarily unavailable media storage.
			if s.log != nil {
				s.log.Warn("upload recovery deferred", "upload", id)
			}
		}
	}
	return nil
}

func (s *Server) persistUpload(u *mediaUpload) error {
	if s.uploadJournal == "" {
		return errors.New("upload journal unavailable")
	}
	r := uploadRecord{ID: u.ID, LibraryID: u.LibraryID, Filename: u.Filename,
		Size: u.Size, Offset: u.Offset, State: u.State, Indexed: u.Indexed, Owner: u.owner,
		Device: u.device, Root: u.root, Digest: u.digest, Temp: u.temp, Touched: u.touched}
	f, err := os.CreateTemp(s.uploadJournal, ".record-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(r); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.uploadJournal, u.ID+".json"))
}

func (s *Server) recoverUpload(id string) error {
	if !accountCursor.MatchString(id) || s.uploadJournal == "" {
		return errors.New("invalid upload identifier")
	}
	if s.uploads[id] != nil {
		return nil
	}
	f, err := os.Open(filepath.Join(s.uploadJournal, id+".json"))
	if err != nil {
		return err
	}
	var r uploadRecord
	err = json.NewDecoder(io.LimitReader(f, 8192)).Decode(&r)
	f.Close()
	digest, hexErr := hex.DecodeString(r.Digest)
	if err != nil || hexErr != nil || len(digest) != 32 || r.ID != id ||
		!accountCursor.MatchString(r.LibraryID) || !accountCursor.MatchString(r.Owner) ||
		!accountCursor.MatchString(r.Device) || r.Size < 1 || r.Size > maxUploadSize ||
		r.Offset < 0 || r.Offset > r.Size ||
		(!validUploadName(r.Filename, "movies") && !validUploadName(r.Filename, "series")) ||
		filepath.Dir(r.Temp) != r.Root || filepath.Base(r.Temp) != ".lartheca-upload-"+id+".part" ||
		(r.State != "pending" && r.State != "complete") {
		return errors.New("invalid upload journal")
	}
	u := &mediaUpload{ID: id, LibraryID: r.LibraryID, Filename: r.Filename,
		Size: r.Size, Offset: r.Offset, State: r.State, Indexed: r.Indexed, owner: r.Owner,
		device: r.Device, root: r.Root, digest: r.Digest, temp: r.Temp, touched: r.Touched}
	if r.State == "pending" {
		if len(s.uploads) >= maxPendingUploads {
			return errors.New("upload capacity reached")
		}
		if _, err := canonicalLibraryPaths(s.mediaRoot, []string{r.Root}); err != nil {
			return err
		}
		info, err := os.Lstat(r.Temp)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("temporary media unavailable")
		}
		file, err := os.OpenFile(r.Temp, os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		opened, err := file.Stat()
		if err != nil || !os.SameFile(info, opened) || opened.Size() < r.Offset {
			file.Close()
			return errors.New("temporary media changed")
		}
		// A crash after linking but before journaling completion is recoverable.
		dest, err := os.Lstat(filepath.Join(r.Root, r.Filename))
		if err == nil && os.SameFile(opened, dest) && r.Offset == r.Size {
			u.State = "complete"
			if err := s.persistUpload(u); err != nil {
				file.Close()
				return err
			}
			file.Close()
			_ = os.Remove(r.Temp)
		} else {
			if err := file.Truncate(r.Offset); err != nil {
				file.Close()
				return err
			}
			u.file = file
		}
	}
	s.uploads[id] = u
	return nil
}

func (s *Server) removeUploadJournal(id string) error {
	if !accountCursor.MatchString(id) || s.uploadJournal == "" {
		return errors.New("invalid upload journal identifier")
	}
	err := os.Remove(filepath.Join(s.uploadJournal, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
