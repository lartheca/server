package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

type CatalogTMDB struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	Overview      string `json:"overview"`
	OriginalTitle string `json:"original_title"`
	Date          string `json:"date"`
	Language      string `json:"language"`
	PosterPath    string `json:"-"`
	PosterID      string `json:"poster_id,omitempty"`
}

type CatalogItem struct {
	ID          string       `json:"id"`
	LibraryID   string       `json:"library_id"`
	ParentID    *string      `json:"parent_id"`
	Kind        string       `json:"kind"`
	Title       string       `json:"title"`
	Original    *string      `json:"original_title"`
	Year        *int         `json:"year"`
	Index       *int         `json:"index_number"`
	ParentIndex *int         `json:"parent_index"`
	Overview    *string      `json:"overview"`
	Available   bool         `json:"available"`
	CanPlay     bool         `json:"can_play"`
	TMDB        *CatalogTMDB `json:"tmdb,omitempty"`
}

type CatalogPage struct {
	Items      []CatalogItem `json:"items"`
	NextCursor *string       `json:"next_cursor"`
}

const catalogItemColumns = `i.id,i.library_id,i.parent_id,i.kind,i.title,i.original_title,i.year,
	i.index_number,i.parent_index,i.overview,CAST(i.metadata AS TEXT),
	EXISTS (SELECT 1 FROM media_files f WHERE f.media_item_id=i.id AND f.missing_since IS NULL),
	g.can_play`

const catalogItemFrom = `
	FROM media_items i JOIN libraries l ON l.id=i.library_id
	JOIN library_grants g ON g.library_id=l.id`

const catalogItemWhere = `
	WHERE g.user_id=? AND l.enabled=? AND l.is_restricted=?
	AND l.universe<>'adult' AND l.media_type IN ('movies','series','music','books','comics','manga','audiobooks')
	AND i.kind<>'scene' AND ` + catalogProfileGuard

const catalogItemSelect = "SELECT " + catalogItemColumns + catalogItemFrom + catalogItemWhere

func catalogArgs(session DeviceSession, unlock string, now time.Time) ([]any, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return nil, ErrSessionDenied
	}
	return []any{session.UserID, true, false, digest, session.ID, session.UserID,
		timeArg(now), timeArg(now), timeArg(now)}, nil
}

type catalogRow interface {
	Scan(...any) error
}

func readCatalogItem(row catalogRow, extra ...any) (CatalogItem, error) {
	var item CatalogItem
	var metadata string
	dest := []any{&item.ID, &item.LibraryID, &item.ParentID, &item.Kind, &item.Title,
		&item.Original, &item.Year, &item.Index, &item.ParentIndex, &item.Overview, &metadata,
		&item.Available, &item.CanPlay}
	err := row.Scan(append(dest, extra...)...)
	if err == nil && (item.Kind == "movie" || item.Kind == "series") {
		item.TMDB = catalogTMDB(metadata)
	}
	item.CanPlay = item.CanPlay && item.Available
	return item, err
}

func catalogTMDB(metadata string) *CatalogTMDB {
	var raw struct {
		TMDB *TMDBSnapshot `json:"tmdb"`
	}
	if json.Unmarshal([]byte(metadata), &raw) != nil || raw.TMDB == nil ||
		raw.TMDB.ID <= 0 || raw.TMDB.Title == "" {
		return nil
	}
	t := raw.TMDB
	return &CatalogTMDB{ID: t.ID, Title: t.Title, Overview: t.Overview, OriginalTitle: t.OriginalTitle,
		Date: t.Date, Language: t.Language, PosterPath: t.PosterPath}
}

func (s *Store) GetCatalogItem(ctx context.Context, session DeviceSession, unlock, id string, now time.Time) (CatalogItem, error) {
	args, err := catalogArgs(session, unlock, now)
	if err != nil {
		return CatalogItem{}, err
	}
	item, err := readCatalogItem(s.db.QueryRowContext(ctx, s.q(catalogItemSelect+" AND i.id=?"), append(args, id)...))
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogItem{}, ErrLibraryNotFound
	}
	return item, err
}

// ListCatalogItems returns either top-level items or direct children, never
// traversing a parent in a different library. Cursors use stable item IDs.
func (s *Store) ListCatalogItems(ctx context.Context, session DeviceSession, unlock, libraryID, parentID, cursor string, limit int, now time.Time) (CatalogPage, error) {
	page := CatalogPage{Items: make([]CatalogItem, 0)}
	if limit < 1 || limit > 200 {
		return page, ErrLibraryInvalid
	}
	if parentID != "" {
		parent, err := s.GetCatalogItem(ctx, session, unlock, parentID, now)
		if err != nil {
			return page, err
		}
		libraryID = parent.LibraryID
	}
	if err := s.CatalogLibraryAllowed(ctx, session, unlock, libraryID, now); err != nil {
		return page, err
	}
	args, err := catalogArgs(session, unlock, now)
	if err != nil {
		return page, err
	}
	query := catalogItemSelect + " AND i.library_id=? AND i.id>?"
	args = append(args, libraryID, cursor)
	if parentID == "" {
		query += " AND i.parent_id IS NULL"
	} else {
		query += " AND i.parent_id=?"
		args = append(args, parentID)
	}
	query += " ORDER BY i.id LIMIT ?"
	rows, err := s.db.QueryContext(ctx, s.q(query), append(args, limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := readCatalogItem(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		cursor := page.Items[limit-1].ID
		page.NextCursor = &cursor
	}
	return page, nil
}

// FindPlayableTMDBMovie resolves an exact provider identity, not a title.
// No restricted, missing or unauthorized item is returned. Prefer the
// deterministic first authorized copy if the same movie exists twice.
func (s *Store) FindPlayableTMDBMovie(ctx context.Context, session DeviceSession, unlock string, tmdbID int64, now time.Time) (CatalogItem, error) {
	if tmdbID <= 0 || tmdbID > 2147483647 {
		return CatalogItem{}, ErrLibraryInvalid
	}
	args, err := catalogArgs(session, unlock, now)
	if err != nil {
		return CatalogItem{}, err
	}
	match := "json_extract(i.external_ids,'$.tmdb')=?"
	if s.dialect == Postgres {
		match = "(i.external_ids->>'tmdb')=?"
	}
	query := catalogItemSelect + " AND i.kind='movie' AND i.parent_id IS NULL AND g.can_play=? AND " + match +
		" AND EXISTS (SELECT 1 FROM media_files f WHERE f.media_item_id=i.id AND f.missing_since IS NULL) ORDER BY i.id LIMIT 1"
	item, err := readCatalogItem(s.db.QueryRowContext(ctx, s.q(query), append(args, true, strconv.FormatInt(tmdbID, 10))...))
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogItem{}, ErrLibraryNotFound
	}
	if err == nil && (item.TMDB == nil || item.TMDB.ID != tmdbID || !item.CanPlay) {
		return CatalogItem{}, ErrLibraryNotFound
	}
	return item, err
}
