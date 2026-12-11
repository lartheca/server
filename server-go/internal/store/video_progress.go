package store

import (
    "context"
    "database/sql"
    "errors"
    "time"
)

type VideoProgress struct {
    Position int64 `json:"position"`
    Completed bool `json:"completed"`
}

// The selected unlock identifies the profile, never a caller-provided profile ID.
// Reuse the live catalogue guard, including the account/device/session and age checks.
const videoProgressFrom = `
    FROM media_items i JOIN libraries l ON l.id=i.library_id
    JOIN library_grants g ON g.library_id=l.id
    JOIN profile_unlocks selected ON selected.token_hash=? AND selected.session_id=? AND selected.user_id=?
`
const videoProgressWhere = `
    WHERE i.id=? AND g.user_id=? AND g.can_play=? AND l.enabled=? AND l.is_restricted=?
    AND l.universe='video' AND ((l.media_type='movies' AND i.kind='movie') OR (l.media_type='series' AND i.kind='episode'))
    AND ` + catalogProfileGuard

func videoProgressArgs(session DeviceSession, unlock, item string, now time.Time) ([]any, error) {
    digest, err := OpaqueTokenDigest(unlock)
    if err != nil {
        return nil, ErrSessionDenied
    }
    return []any{digest, session.ID, session.UserID, item, session.UserID, true, true, false,
        digest, session.ID, session.UserID, timeArg(now), timeArg(now), timeArg(now)}, nil
}

func (s *Store) GetVideoProgress(ctx context.Context, session DeviceSession, unlock, item string, now time.Time) (VideoProgress, error) {
    var p VideoProgress
    args, err := videoProgressArgs(session, unlock, item, now)
    if err != nil {
        return p, err
    }
    err = s.db.QueryRowContext(ctx, s.q(`SELECT COALESCE(progress.position,0), COALESCE(progress.completed, ?)`+
        videoProgressFrom+` LEFT JOIN profile_progress progress ON progress.profile_id=selected.profile_id AND progress.media_item_id=i.id `+
        videoProgressWhere), append([]any{false}, args...)...).Scan(&p.Position, &p.Completed)
    if errors.Is(err, sql.ErrNoRows) {
        return p, ErrLibraryNotFound
    }
    return p, err
}

func (s *Store) PutVideoProgress(ctx context.Context, session DeviceSession, unlock, item string, p VideoProgress, now time.Time) error {
    if p.Position < 0 {
        return ErrLibraryInvalid
    }
    args, err := videoProgressArgs(session, unlock, item, now)
    if err != nil {
        return err
    }
    result, err := s.db.ExecContext(ctx, s.q(`
        INSERT INTO profile_progress(profile_id,media_item_id,position,completed,updated_at)
        SELECT selected.profile_id,i.id,?,?,?`+videoProgressFrom+videoProgressWhere+`
        ON CONFLICT(profile_id,media_item_id) DO UPDATE SET
            position=excluded.position, completed=excluded.completed, updated_at=excluded.updated_at
    `), append([]any{p.Position, p.Completed, timeArg(now)}, args...)...)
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
