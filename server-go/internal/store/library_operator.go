package store

import (
	"context"
	"database/sql"
	"strings"
)

// OperatorLibraries is for local CLI use only. Never expose it via HTTP.
func (s *Store) OperatorLibraries(ctx context.Context) ([]ManagedLibrary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.id,l.name,l.universe,l.is_restricted,l.media_type,l.enabled,p.path
		FROM libraries l LEFT JOIN library_paths p ON p.library_id=l.id ORDER BY l.id,p.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ManagedLibrary, 0)
	for rows.Next() {
		var l ManagedLibrary
		var path sql.NullString
		if err := rows.Scan(&l.ID, &l.Name, &l.Universe, &l.Restricted, &l.MediaType, &l.Enabled, &path); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != l.ID {
			l.Paths = make([]string, 0)
			out = append(out, l)
		}
		if path.Valid {
			out[len(out)-1].Paths = append(out[len(out)-1].Paths, path.String)
		}
	}
	return out, rows.Err()
}

// OperatorCreateLibrary is a trusted local filesystem operator operation.
// The owner must be an existing active administrator; no grant is implicit.
func (s *Store) OperatorCreateLibrary(ctx context.Context, owner, name, kind, path string, enabled bool) (ManagedLibrary, error) {
	l := ManagedLibrary{ID: NewID(), Name: name, Universe: LibraryUniverse(kind), MediaType: kind, Paths: []string{path}, Enabled: enabled}
	if l.Universe == "" || strings.TrimSpace(name) == "" {
		return ManagedLibrary{}, ErrLibraryInvalid
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE server_appearance SET revision=revision WHERE id=1"); err != nil {
			return err
		}
		var user string
		if err := tx.QueryRowContext(ctx, s.q("SELECT id FROM users WHERE lower(username)=lower(?) AND is_admin=? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>CURRENT_TIMESTAMP)"), owner, true).Scan(&user); err != nil {
			return err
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
			if pathsOverlap(existing, path) {
				rows.Close()
				return ErrLibraryConflict
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.q("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) VALUES (?,?,?,?,?,?)"), l.ID, l.Name, l.Universe, false, l.MediaType, l.Enabled); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.q("INSERT INTO library_paths(library_id,path) VALUES (?,?)"), l.ID, path); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.q("INSERT INTO library_grants(user_id,library_id,can_play,can_manage) VALUES (?,?,?,?)"), user, l.ID, true, true)
		return err
	})
	if err != nil {
		return ManagedLibrary{}, err
	}
	return l, nil
}

func (s *Store) OperatorSetLibraryEnabled(ctx context.Context, id string, enabled bool) error {
	res, err := s.db.ExecContext(ctx, s.q("UPDATE libraries SET enabled=? WHERE id=? AND is_restricted=? AND media_type<>?"), enabled, id, false, "legacy")
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLibraryNotFound
	}
	return nil
}
