package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// UpdateManagedLibrary renames a configured library and adds canonical roots.
// Existing roots and media type are immutable here, so no indexed files or
// playback history become orphaned by a configuration edit.
func (s *Store) UpdateManagedLibrary(ctx context.Context, session DeviceSession, unlock, id, name string, paths []string, now time.Time) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		len(paths) < 1 || len(paths) > 16 {
		return ErrLibraryInvalid
	}
	for i, path := range paths {
		if len(path) > 1024 || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(filepath.Separator) {
			return ErrLibraryInvalid
		}
		for _, other := range paths[:i] {
			if pathsOverlap(path, other) {
				return ErrLibraryConflict
			}
		}
	}
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Same cross-process configuration lock as library registration.
		res, err := tx.ExecContext(ctx, s.q("UPDATE server_appearance SET revision=revision WHERE id=1 AND "+providerAdminGuard), args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrAppearanceDenied
		}
		var found bool
		err = tx.QueryRowContext(ctx, s.q("SELECT EXISTS (SELECT 1 FROM libraries WHERE id=? AND is_restricted=? AND universe<>'adult' AND media_type<>'legacy')"), id, false).Scan(&found)
		if err != nil {
			return err
		}
		if !found {
			return ErrLibraryNotFound
		}
		existing := make(map[string]bool)
		rows, err := tx.QueryContext(ctx, "SELECT library_id,path FROM library_paths")
		if err != nil {
			return err
		}
		for rows.Next() {
			var owner, path string
			if err := rows.Scan(&owner, &path); err != nil {
				rows.Close()
				return err
			}
			if owner == id {
				existing[path] = true
				kept := false
				for _, next := range paths {
					if next == path {
						kept = true
						break
					}
				}
				if !kept {
					rows.Close()
					return ErrLibraryConflict
				}
			} else {
				for _, next := range paths {
					if pathsOverlap(next, path) {
						rows.Close()
						return ErrLibraryConflict
					}
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, s.q("UPDATE libraries SET name=? WHERE id=? AND is_restricted=? AND universe<>'adult' AND media_type<>'legacy' AND "+providerAdminGuard),
			append([]any{name, id, false}, args...)...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrAppearanceDenied
		}
		for _, path := range paths {
			if !existing[path] {
				if _, err := tx.ExecContext(ctx, s.q("INSERT INTO library_paths(library_id,path) VALUES (?,?)"), id, path); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// DeleteEmptyManagedLibrary removes configuration and grants only. Refusing
// populated libraries prevents cascading deletion of media and progress.
// This method never accesses or deletes files on disk.
func (s *Store) DeleteEmptyManagedLibrary(ctx context.Context, session DeviceSession, unlock, id string, now time.Time) error {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.q("UPDATE server_appearance SET revision=revision WHERE id=1 AND "+providerAdminGuard), args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrAppearanceDenied
		}
		// Lock the library row before checking contents; serialize with any
		// foreign-key insertion referencing this library.
		if s.dialect == Postgres {
			var locked string
			err := tx.QueryRowContext(ctx, s.q("SELECT id FROM libraries WHERE id=? FOR UPDATE"), id).Scan(&locked)
			if err == sql.ErrNoRows {
				return ErrLibraryNotFound
			}
			if err != nil {
				return err
			}
		}
		res, err = tx.ExecContext(ctx, s.q("UPDATE libraries SET name=name WHERE id=? AND enabled=? AND is_restricted=? AND universe<>'adult' AND media_type<>'legacy' AND "+providerAdminGuard),
			append([]any{id, false, false}, args...)...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrLibraryConflict
		}
		res, err = tx.ExecContext(ctx, s.q(`DELETE FROM libraries
			WHERE id=? AND enabled=? AND is_restricted=? AND universe<>'adult' AND media_type<>'legacy'
			AND NOT EXISTS (SELECT 1 FROM media_items WHERE library_id=libraries.id)
			AND `+providerAdminGuard), append([]any{id, false, false}, args...)...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrLibraryConflict
		}
		return nil
	})
}
