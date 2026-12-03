package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/lartheca/server/server-go/internal/library"
)

// Compile-time check: Store implements the scanner's storage.
var _ library.Store = (*Store)(nil)

// SQL used by the library scanner. Kept as constants so they can be reviewed
// and checked against the schema in one place.
const (
	qLibraryFiles = `
SELECT f.id, f.media_item_id, f.path, f.size_bytes, f.mtime, f.missing_since IS NOT NULL
FROM media_files f
JOIN media_items i ON i.id = f.media_item_id
WHERE i.library_id = ?`

	qFindItemByTitle = `
SELECT id FROM media_items
WHERE library_id = ? AND kind = ? AND title = ? AND year IS NOT DISTINCT FROM ?
  AND parent_id IS NOT DISTINCT FROM ? AND index_number IS NOT DISTINCT FROM ?
LIMIT 1`

	// Episodes are identified by their number, not their title, which
	// metadata providers may rename later.
	qFindItemByIndex = `
SELECT id FROM media_items
WHERE library_id = ? AND kind = ? AND year IS NOT DISTINCT FROM ?
  AND parent_id IS NOT DISTINCT FROM ? AND index_number IS NOT DISTINCT FROM ?
LIMIT 1`

	qInsertItem = `
INSERT INTO media_items (id, library_id, parent_id, kind, title, sort_title, year, index_number, parent_index, metadata)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	qInsertFile = `
INSERT INTO media_files (id, media_item_id, path, size_bytes, mtime)
VALUES (?, ?, ?, ?, ?)`

	qUpdateFile = `
UPDATE media_files
SET size_bytes = ?, mtime = ?, probe = NULL, container = NULL, duration_ms = NULL, missing_since = NULL
WHERE id = ?`

	qMarkMissing = `
UPDATE media_files SET missing_since = ? WHERE id = ? AND missing_since IS NULL`
)

func (s *Store) Files(ctx context.Context, libraryID string) (map[string]library.FileRecord, error) {
	rows, err := s.db.QueryContext(ctx, s.q(qLibraryFiles), libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]library.FileRecord{}
	for rows.Next() {
		var r library.FileRecord
		if err := rows.Scan(&r.ID, &r.ItemID, &r.Path, &r.Size, dbTime{&r.MTime}, &r.Missing); err != nil {
			return nil, err
		}
		out[r.Path] = r
	}
	return out, rows.Err()
}

func (s *Store) EnsureMovie(ctx context.Context, libraryID string, m library.Movie) (string, error) {
	var id string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.ensureItem(ctx, tx, item{
			library: libraryID, kind: "movie", title: m.Title, year: nullInt(m.Year),
		})
		return err
	})
	return id, err
}

func (s *Store) EnsureEpisode(ctx context.Context, libraryID string, e library.Episode) (string, error) {
	var id string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		seriesID, err := s.ensureItem(ctx, tx, item{
			library: libraryID, kind: "series", title: e.Series, year: nullInt(e.SeriesYear),
		})
		if err != nil {
			return err
		}
		seasonID, err := s.ensureItem(ctx, tx, item{
			library: libraryID, kind: "season", parent: seriesID,
			title: seasonTitle(e.Season), index: sql.NullInt64{Int64: int64(e.Season), Valid: true},
		})
		if err != nil {
			return err
		}
		meta := "{}"
		if e.EndEpisode > e.Episode {
			b, _ := json.Marshal(map[string]int{"end_episode": e.EndEpisode})
			meta = string(b)
		}
		title := e.Title
		if title == "" {
			title = fmt.Sprintf("Episode %d", e.Episode)
		}
		id, err = s.ensureItem(ctx, tx, item{
			library: libraryID, kind: "episode", parent: seasonID, title: title,
			index:        sql.NullInt64{Int64: int64(e.Episode), Valid: true},
			parentIndex:  sql.NullInt64{Int64: int64(e.Season), Valid: true},
			metadata:     meta,
			matchByIndex: true,
		})
		return err
	})
	return id, err
}

func (s *Store) AddFile(ctx context.Context, itemID string, f library.FileInfo) error {
	_, err := s.db.ExecContext(ctx, s.q(qInsertFile), NewID(), itemID, f.Path, f.Size, timeArg(f.MTime))
	return err
}

func (s *Store) UpdateFile(ctx context.Context, fileID string, f library.FileInfo) error {
	res, err := s.db.ExecContext(ctx, s.q(qUpdateFile), f.Size, timeArg(f.MTime), fileID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("update file %s: %w", fileID, sql.ErrNoRows)
	}
	return nil
}

func (s *Store) MarkMissing(ctx context.Context, fileIDs []string, at time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, s.q(qMarkMissing))
		if err != nil {
			return err
		}
		defer stmt.Close()
		ts := timeArg(at)
		for _, id := range fileIDs {
			if _, err := stmt.ExecContext(ctx, ts, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- helpers -----------------------------------------------------------------

type item struct {
	library, kind, parent, title string
	year, index, parentIndex     sql.NullInt64
	metadata                     string
	matchByIndex                 bool
}

func (s *Store) ensureItem(ctx context.Context, tx *sql.Tx, it item) (string, error) {
	parent := sql.NullString{String: it.parent, Valid: it.parent != ""}

	q, args := qFindItemByTitle, []any{it.library, it.kind, it.title, it.year, parent, it.index}
	if it.matchByIndex {
		q, args = qFindItemByIndex, []any{it.library, it.kind, it.year, parent, it.index}
	}
	var id string
	switch err := tx.QueryRowContext(ctx, s.q(q), args...).Scan(&id); {
	case err == nil:
		return id, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}

	if it.metadata == "" {
		it.metadata = "{}"
	}
	id = NewID()
	_, err := tx.ExecContext(ctx, s.q(qInsertItem),
		id, it.library, parent, it.kind, it.title, SortTitle(it.title),
		it.year, it.index, it.parentIndex, it.metadata)
	return id, err
}

func nullInt(v int) sql.NullInt64 { return sql.NullInt64{Int64: int64(v), Valid: v != 0} }

func seasonTitle(n int) string {
	if n == 0 {
		return "Specials"
	}
	return fmt.Sprintf("Season %d", n)
}

// SortTitle lowercases and drops a leading article, so "The Matrix" sorts
// under M and "L'Odyssée" under O.
func SortTitle(title string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	for _, art := range []string{"the ", "a ", "an ", "le ", "la ", "les ", "l'", "l’", "un ", "une ", "der ", "die ", "das ", "el ", "los ", "las "} {
		if rest, ok := strings.CutPrefix(t, art); ok && rest != "" {
			t = rest
			break
		}
	}
	return strings.TrimLeftFunc(t, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
