package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// Library is the part of a library the scanner needs.
type Library struct {
	ID        string
	Universe  string // "video", "music", ...
	MediaType string // movies or series; empty preserves legacy scanner callers
	MediaRoot string // canonical configured root for managed scans
	Paths     []string
}

// FileInfo describes a file found on disk.
type FileInfo struct {
	Path  string // absolute
	Size  int64
	MTime time.Time
}

// FileRecord is a file already known to the catalogue.
type FileRecord struct {
	ID      string
	ItemID  string
	Path    string
	Size    int64
	MTime   time.Time
	Missing bool
}

// Store persists what the scanner finds. The SQLite implementation lives in
// internal/store; tests use an in-memory one.
type Store interface {
	// Files returns every file of the library, keyed by absolute path.
	Files(ctx context.Context, libraryID string) (map[string]FileRecord, error)
	// EnsureMovie returns the movie item for m, creating it if needed.
	EnsureMovie(ctx context.Context, libraryID string, m Movie) (itemID string, err error)
	// EnsureEpisode returns the episode item for e, creating the series,
	// season and episode items as needed.
	EnsureEpisode(ctx context.Context, libraryID string, e Episode) (itemID string, err error)
	// AddFile attaches a new file to an item.
	AddFile(ctx context.Context, itemID string, f FileInfo) error
	// UpdateFile records a changed size or mtime, clears the stored probe
	// result and the missing flag.
	UpdateFile(ctx context.Context, fileID string, f FileInfo) error
	// MarkMissing flags files that are no longer on disk. They are kept, so
	// that progress survives a drive that is temporarily unmounted.
	MarkMissing(ctx context.Context, fileIDs []string, at time.Time) error
}

// ErrUnsupportedUniverse is returned for universes the scanner cannot index yet.
var ErrUnsupportedUniverse = errors.New("library: universe not supported by the scanner yet")

// Report summarizes one scan.
type Report struct {
	Added, Updated, Unchanged, Missing, Skipped int
	// FileErrors are per-file problems; the scan continues past them.
	FileErrors []error
}

// Scanner walks library folders and reconciles them with the Store.
type Scanner struct {
	Store Store
	Log   *slog.Logger
	Now   func() time.Time
}

// Scan indexes every path of lib. A root that cannot be read aborts nothing
// but is reported, and files under it are NOT marked missing: an unmounted
// NAS must not look like a deleted library.
func (s *Scanner) Scan(ctx context.Context, lib Library) (Report, error) {
	var rep Report
	if lib.Universe != "video" || (lib.MediaType != "" && lib.MediaType != "movies" && lib.MediaType != "series") {
		return rep, ErrUnsupportedUniverse
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	log := s.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	known, err := s.Store.Files(ctx, lib.ID)
	if err != nil {
		return rep, fmt.Errorf("load known files: %w", err)
	}
	seen := make(map[string]bool, len(known))
	// Roots and folders that could not be read: nothing under them is known to
	// be gone.
	var unreadable []string

	for _, root := range lib.Paths {
		if err := checkManagedRoot(lib, root); err != nil {
			log.Warn("library root unavailable, skipping", "library", lib.ID, "root", root, "err", err)
			rep.FileErrors = append(rep.FileErrors, err)
			unreadable = append(unreadable, root)
			continue
		}
		walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				rep.FileErrors = append(rep.FileErrors, err)
				unreadable = append(unreadable, path)
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if path != root && IgnoreDir(d.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if IgnoreFile(d.Name()) || !IsVideo(d.Name()) {
				rep.Skipped++
				return nil
			}
			if lib.MediaType == "series" {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				if _, ok := ParseEpisode(rel); !ok {
					rep.Skipped++
					return nil
				}
			}
			if lib.MediaType == "movies" {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				if _, ok := ParseEpisode(rel); ok {
					rep.Skipped++
					return nil
				}
			}
			seen[path] = true
			if err := s.indexFile(ctx, lib, root, path, known, &rep); err != nil {
				rep.FileErrors = append(rep.FileErrors, fmt.Errorf("%s: %w", path, err))
			}
			return nil
		})
		if walkErr != nil {
			return rep, walkErr
		}
	}

	var missing []string
	for path, rec := range known {
		if seen[path] || rec.Missing || underAny(path, unreadable) {
			continue
		}
		missing = append(missing, rec.ID)
	}
	if len(missing) > 0 {
		if err := s.Store.MarkMissing(ctx, missing, now()); err != nil {
			return rep, fmt.Errorf("mark missing: %w", err)
		}
		rep.Missing = len(missing)
	}

	log.Info("library scanned", "library", lib.ID,
		"added", rep.Added, "updated", rep.Updated, "unchanged", rep.Unchanged,
		"missing", rep.Missing, "skipped", rep.Skipped, "errors", len(rep.FileErrors))
	return rep, nil
}

func (s *Scanner) indexFile(ctx context.Context, lib Library, root, path string, known map[string]FileRecord, rep *Report) error {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if canonical != path || !underAny(canonical, []string{root}) {
		return errors.New("library: file path is not confined")
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return nil
	}
	info := FileInfo{Path: path, Size: st.Size(), MTime: st.ModTime().UTC().Truncate(time.Millisecond)}

	if rec, ok := known[path]; ok {
		if rec.Size == info.Size && rec.MTime.Equal(info.MTime) && !rec.Missing {
			rep.Unchanged++
			return nil
		}
		if err := s.Store.UpdateFile(ctx, rec.ID, info); err != nil {
			return err
		}
		rep.Updated++
		return nil
	}

	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	var itemID string
	if ep, ok := ParseEpisode(rel); ok && lib.MediaType != "movies" {
		itemID, err = s.Store.EnsureEpisode(ctx, lib.ID, ep)
	} else {
		itemID, err = s.Store.EnsureMovie(ctx, lib.ID, ParseMovie(rel))
	}
	if err != nil {
		return err
	}
	if err := s.Store.AddFile(ctx, itemID, info); err != nil {
		return err
	}
	rep.Added++
	return nil
}

func checkManagedRoot(lib Library, root string) error {
	if lib.MediaRoot != "" {
		base, err := filepath.EvalSymlinks(lib.MediaRoot)
		if err != nil {
			return err
		}
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			return err
		}
		if canonical != root || canonical == base || !underAny(canonical, []string{base}) {
			return errors.New("library: root is not confined")
		}
	}
	return checkRoot(root)
}

func checkRoot(root string) error {
	st, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s: not a directory", root)
	}
	f, err := os.Open(root)
	if err != nil {
		return err
	}
	defer f.Close()
	// An empty mount point usually means the drive is not mounted.
	if _, err := f.Readdirnames(1); err != nil {
		return fmt.Errorf("%s: empty or unreadable: %w", root, err)
	}
	return nil
}

func underAny(path string, roots []string) bool {
	for _, r := range roots {
		if rel, err := filepath.Rel(r, path); err == nil && rel != ".." && !startsWithDotDot(rel) {
			return true
		}
	}
	return false
}

func startsWithDotDot(rel string) bool {
	return len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator)
}
