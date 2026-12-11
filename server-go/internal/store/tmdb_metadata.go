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
    if kind != "movie" && kind != "series" { return ErrLibraryInvalid }
    args, err := providerAdminArgs(session, unlock, now)
    if err != nil { return err }
    var update string
    objectGuard := "json_type(external_ids)='object' AND json_type(metadata)='object'"
    if s.dialect == Postgres { objectGuard = "jsonb_typeof(external_ids)='object' AND jsonb_typeof(metadata)='object'" }
    values := []any{}
    if snapshot == nil {
        if s.dialect == Postgres {
            update = "external_ids=external_ids-'tmdb', metadata=metadata-'tmdb'"
        } else {
            update = "external_ids=json_remove(external_ids,'$.tmdb'), metadata=json_remove(metadata,'$.tmdb')"
        }
    } else {
        if snapshot.ID <= 0 || snapshot.Title == "" { return ErrLibraryInvalid }
        raw, err := json.Marshal(snapshot)
        if err != nil || len(raw) > 65536 { return ErrLibraryInvalid }
        if s.dialect == Postgres {
            update = "external_ids=jsonb_set(external_ids,'{tmdb}',CAST(? AS jsonb)), metadata=jsonb_set(metadata,'{tmdb}',CAST(? AS jsonb))"
        } else {
            update = "external_ids=json_set(external_ids,'$.tmdb',json(?)), metadata=json_set(metadata,'$.tmdb',json(?))"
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
