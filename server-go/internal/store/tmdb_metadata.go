package store

import (
    "context"
    "encoding/json"
    "strconv"
    "time"
)

// TMDBSnapshot contains only verified, ordinary movie/series provider data.
// Keep scanner titles and all other provider keys untouched.
type TMDBSnapshot struct {
    ID int64 `json:"id"`
    Title string `json:"title"`
    Overview string `json:"overview"`
    OriginalTitle string `json:"original_title"`
    Date string `json:"date"`
    PosterPath string `json:"poster_path"`
    Language string `json:"language"`
}

// SetTMDBMetadata changes only the tmdb keys, atomically, on a visible
// ordinary top-level movie or series. Recheck admin and catalogue grant at write.
func (s *Store) SetTMDBMetadata(ctx context.Context, session DeviceSession, unlock, id, kind string, snapshot *TMDBSnapshot, now time.Time) error {
    return s.setTMDBMetadata(ctx, session, unlock, id, kind, snapshot, now, false)
}

// Automatically link only an untouched item. A manual removal is an explicit
// opt-out; a concurrent manual link must never be replaced by a scan.
func (s *Store) SetAutomaticTMDBMetadata(ctx context.Context, session DeviceSession, unlock, id, kind string, snapshot *TMDBSnapshot, now time.Time) error {
    if snapshot == nil { return ErrLibraryInvalid }
    return s.setTMDBMetadata(ctx, session, unlock, id, kind, snapshot, now, true)
}

func (s *Store) setTMDBMetadata(ctx context.Context, session DeviceSession, unlock, id, kind string, snapshot *TMDBSnapshot, now time.Time, automatic bool) error {
    if kind != "movie" && kind != "series" { return ErrLibraryInvalid }
    args, err := providerAdminArgs(session, unlock, now)
    if err != nil { return err }
    var update string
    objectGuard := "json_type(external_ids)='object' AND json_type(metadata)='object'"
    if s.dialect == Postgres { objectGuard = "jsonb_typeof(external_ids)='object' AND jsonb_typeof(metadata)='object'" }
    if automatic {
        if s.dialect == Postgres {
            // Avoid JSONB's question-mark operator: s.q rewrites SQL placeholders.
            objectGuard = "jsonb_typeof(external_ids)='object' AND jsonb_typeof(metadata)='object' AND (external_ids->'tmdb') IS NULL AND (metadata->'tmdb') IS NULL AND (metadata->'tmdb_auto_disabled') IS NULL"
        } else {
            objectGuard += " AND json_type(external_ids,'$.tmdb') IS NULL AND json_type(metadata,'$.tmdb') IS NULL AND json_type(metadata,'$.tmdb_auto_disabled') IS NULL"
        }
    }
    values := []any{}
    if snapshot == nil {
        if s.dialect == Postgres {
            update = "external_ids=external_ids-'tmdb', metadata=jsonb_set(metadata-'tmdb','{tmdb_auto_disabled}','true'::jsonb)"
        } else {
            update = "external_ids=json_remove(external_ids,'$.tmdb'), metadata=json_set(json_remove(metadata,'$.tmdb'),'$.tmdb_auto_disabled',json('true'))"
        }
    } else {
        if snapshot.ID <= 0 || snapshot.Title == "" { return ErrLibraryInvalid }
        raw, err := json.Marshal(snapshot)
        if err != nil || len(raw) > 65536 { return ErrLibraryInvalid }
        if s.dialect == Postgres {
            update = "external_ids=jsonb_set(external_ids,'{tmdb}',CAST(? AS jsonb)), metadata=jsonb_set(metadata-'tmdb_auto_disabled','{tmdb}',CAST(? AS jsonb))"
        } else {
            update = "external_ids=json_set(external_ids,'$.tmdb',json(?)), metadata=json_set(json_remove(metadata,'$.tmdb_auto_disabled'),'$.tmdb',json(?))"
        }
        values = append(values, strconv.Quote(strconv.FormatInt(snapshot.ID,10)), string(raw))
    }
    values = append(values, timeArg(now), id, kind, true, false, session.UserID)
    values = append(values, args...)
    result, err := s.db.ExecContext(ctx, s.q("UPDATE media_items SET "+update+`,updated_at=?
        WHERE id=? AND kind=? AND parent_id IS NULL
        AND EXISTS (SELECT 1 FROM libraries l JOIN library_grants g ON g.library_id=l.id
            WHERE l.id=media_items.library_id AND l.enabled=? AND l.is_restricted=?
            AND l.universe<>'adult' AND l.media_type IN ('movies','series') AND g.user_id=?)
        AND `+objectGuard+` AND `+providerAdminGuard), values...)
    if err != nil { return err }
    n, err := result.RowsAffected()
    if err == nil && n != 1 { return ErrLibraryNotFound }
    return err
}

// ListAutomaticTMDBCandidates exposes only visible ordinary top-level items
// which have not already been linked or explicitly excluded by an admin.
// A small bounded batch avoids monopolizing the provider or scan request.
func (s *Store) ListAutomaticTMDBCandidates(ctx context.Context, session DeviceSession, unlock, libraryID string, now time.Time) ([]CatalogItem, error) {
    args, err := catalogArgs(session, unlock, now)
    if err != nil { return nil, err }
    guard, err := providerAdminArgs(session, unlock, now)
    if err != nil { return nil, err }
    missing := "json_type(i.external_ids)='object' AND json_type(i.metadata)='object' AND json_type(i.external_ids,'$.tmdb') IS NULL AND json_type(i.metadata,'$.tmdb') IS NULL AND json_type(i.metadata,'$.tmdb_auto_disabled') IS NULL"
    if s.dialect == Postgres {
        missing = "jsonb_typeof(i.external_ids)='object' AND jsonb_typeof(i.metadata)='object' AND (i.external_ids->'tmdb') IS NULL AND (i.metadata->'tmdb') IS NULL AND (i.metadata->'tmdb_auto_disabled') IS NULL"
    }
    query := catalogItemSelect+" AND i.library_id=? AND i.parent_id IS NULL AND i.kind IN ('movie','series') AND i.year IS NOT NULL AND i.year BETWEEN 1888 AND 2100 AND "+missing+" AND "+providerAdminGuard+" ORDER BY i.updated_at DESC, i.id LIMIT 8"
    args = append(args, libraryID)
    args = append(args, guard...)
    rows, err := s.db.QueryContext(ctx, s.q(query), args...)
    if err != nil { return nil, err }
    defer rows.Close()
    items := make([]CatalogItem, 0, 8)
    for rows.Next() {
        item, err := readCatalogItem(rows)
        if err != nil { return nil, err }
        items = append(items, item)
    }
    return items, rows.Err()
}
