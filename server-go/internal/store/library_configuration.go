package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

var ErrLibraryConflict = errors.New("store: library path overlaps an existing library")
var ErrLibraryNotFound = errors.New("store: library not found")
var ErrLibraryInvalid = errors.New("store: invalid library configuration")

type ManagedLibrary struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Universe   string   `json:"universe"`
	Restricted bool     `json:"is_restricted"`
	MediaType  string   `json:"media_type"`
	Paths      []string `json:"paths"`
	Enabled    bool     `json:"enabled"`
}

func LibraryUniverse(kind string) string {
	switch kind {
	case "movies", "series":
		return "video"
	case "music":
		return "music"
	case "books", "comics", "manga":
		return "reading"
	case "audiobooks":
		return "audiobook"
	default:
		return ""
	}
}

func pathsOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) ||
		strings.HasPrefix(b, a+string(filepath.Separator))
}

// ListManagedLibraries does not expose storage paths to ordinary accounts.
func (s *Store) ListManagedLibraries(ctx context.Context, session DeviceSession, unlock string, now time.Time) ([]ManagedLibrary, error) {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return nil, err
	}
	out := make([]ManagedLibrary, 0)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var allowed bool
		if err := tx.QueryRowContext(ctx, s.q("SELECT "+providerAdminGuard), args...).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrAppearanceDenied
		}
		rows, err := tx.QueryContext(ctx, s.q(`
			SELECT l.id,l.name,l.universe,l.is_restricted,l.media_type,l.enabled,p.path
			FROM libraries l LEFT JOIN library_paths p ON p.library_id=l.id
			WHERE `+providerAdminGuard+` ORDER BY l.id,p.path`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l ManagedLibrary
			var path sql.NullString
			if err := rows.Scan(&l.ID, &l.Name, &l.Universe, &l.Restricted, &l.MediaType, &l.Enabled, &path); err != nil {
				return err
			}
			if l.Universe == "adult" && l.Restricted {
				l.MediaType = "private"
			}
			if len(out) == 0 || out[len(out)-1].ID != l.ID {
				l.Paths = make([]string, 0)
				out = append(out, l)
			}
			if path.Valid {
				out[len(out)-1].Paths = append(out[len(out)-1].Paths, path.String)
			}
		}
		return rows.Err()
	})
	return out, err
}

// CreateManagedLibrary registers canonical paths previously validated by the API.
// A database write lock serializes configuration changes across API processes.
func (s *Store) CreateManagedLibrary(ctx context.Context, session DeviceSession, unlock, name, kind string, paths []string, enabled bool, now time.Time) (ManagedLibrary, error) {
	return s.CreateManagedLibraryWithRestriction(ctx, session, unlock, name, kind, paths, enabled, false, now)
}

// Restricted roots may be reserved by an administrator, but remain disabled
// and receive no implicit grants until a dedicated access flow exists.
func (s *Store) CreateManagedLibraryWithRestriction(ctx context.Context, session DeviceSession, unlock, name, kind string, paths []string, enabled, restricted bool, now time.Time) (ManagedLibrary, error) {
	if kind == "private" {
		restricted = true
	}
	if restricted && enabled {
		return ManagedLibrary{}, ErrLibraryInvalid
	}
	l := ManagedLibrary{ID: NewID(), Name: name, Universe: LibraryUniverse(kind), MediaType: kind, Paths: paths, Enabled: enabled, Restricted: restricted}
	// The existing database supports the adult universe but has a fixed media_type
	// CHECK. Reserve a legacy subtype until private indexing is implemented.
	storedKind := kind
	if kind == "private" {
		l.Universe = "adult"
		storedKind = "legacy"
	}
	if l.Universe == "" || strings.TrimSpace(name) == "" || len(paths) < 1 || len(paths) > 16 {
		return ManagedLibrary{}, ErrLibraryInvalid
	}
	for i, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(filepath.Separator) {
			return ManagedLibrary{}, ErrLibraryInvalid
		}
		for _, other := range paths[:i] {
			if pathsOverlap(path, other) {
				return ManagedLibrary{}, ErrLibraryConflict
			}
		}
	}
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return ManagedLibrary{}, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Lock the singleton appearance row before checking all roots. This
		// serializes registrations on PostgreSQL and acquires SQLite's writer lock.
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
		rows, err := tx.QueryContext(ctx, "SELECT path FROM library_paths")
		if err != nil {
			return err
		}
		for rows.Next() {
			var existing string
			if err := rows.Scan(&existing); err != nil {
				rows.Close()
				return err
			}
			for _, path := range paths {
				if pathsOverlap(path, existing) {
					rows.Close()
					return ErrLibraryConflict
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, s.q("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) SELECT ?,?,?,?,?,? WHERE "+providerAdminGuard), append([]any{l.ID, l.Name, l.Universe, l.Restricted, storedKind, l.Enabled}, args...)...)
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
			if _, err := tx.ExecContext(ctx, s.q("INSERT INTO library_paths(library_id,path) VALUES (?,?)"), l.ID, path); err != nil {
				return err
			}
		}
		if l.Restricted {
			return nil
		}
		_, err = tx.ExecContext(ctx, s.q("INSERT INTO library_grants(user_id,library_id,can_play,can_manage) VALUES (?,?,?,?)"), session.UserID, l.ID, true, true)
		return err
	})
	if err != nil {
		return ManagedLibrary{}, err
	}
	return l, nil
}

func (s *Store) SetLibraryEnabled(ctx context.Context, session DeviceSession, unlock, id string, enabled bool, now time.Time) error {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	var allowed bool
	if err := s.db.QueryRowContext(ctx, s.q("SELECT "+providerAdminGuard), args...).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrAppearanceDenied
	}
	result, err := s.db.ExecContext(ctx, s.q("UPDATE libraries SET enabled=? WHERE id=? AND is_restricted=? AND media_type<>? AND "+providerAdminGuard), append([]any{enabled, id, false, "legacy"}, args...)...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLibraryNotFound
	}
	return nil
}

// DeleteEmptyLibrary removes configuration only, never filesystem contents.
// Populated or enabled libraries cannot be deleted by this operation.
func (s *Store) DeleteEmptyLibrary(ctx context.Context, session DeviceSession, unlock, id string, now time.Time) error {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.q("UPDATE server_appearance SET revision=revision WHERE id=1 AND "+providerAdminGuard), args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrAppearanceDenied
		}
		result, err = tx.ExecContext(ctx, s.q(`DELETE FROM libraries
			WHERE id=? AND enabled=false
			AND NOT EXISTS (SELECT 1 FROM media_items i WHERE i.library_id=libraries.id)
			AND `+providerAdminGuard), append([]any{id}, args...)...)
		if err != nil {
			return err
		}
		n, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrLibraryConflict
		}
		return nil
	})
}
