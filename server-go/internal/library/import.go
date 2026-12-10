package library

import (
	"context"
	"errors"
	"path/filepath"
)

// Import indexes one published file. It never marks unrelated files missing.
// Callers serialize imports and scans and authorize the library beforehand.
func (s *Scanner) Import(ctx context.Context, lib Library, root, path string) (Report, error) {
	var report Report
	if lib.Universe != "video" || (lib.MediaType != "movies" && lib.MediaType != "series") {
		return report, ErrUnsupportedUniverse
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	configured := false
	for _, p := range lib.Paths {
		if p == root {
			configured = true
		}
	}
	if !configured || !underAny(path, []string{root}) || path == root {
		return report, errors.New("library: unconfigured import destination")
	}
	if err := checkManagedRoot(lib, root); err != nil {
		return report, err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return report, err
	}
	_, episode := ParseEpisode(rel)
	if IgnoreFile(filepath.Base(path)) || !IsVideo(path) || episode != (lib.MediaType == "series") {
		return report, errors.New("library: unsupported import file")
	}
	known, err := s.Store.Files(ctx, lib.ID)
	if err != nil {
		return report, err
	}
	err = s.indexFile(ctx, lib, root, path, known, &report)
	if err == nil && report.Added+report.Updated+report.Unchanged == 0 {
		err = errors.New("library: import file not indexed")
	}
	return report, err
}
