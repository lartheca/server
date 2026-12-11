package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type MediaFlags struct {
	Favorite  bool `json:"favorite"`
	Watchlist bool `json:"watchlist"`
}

// Use the same live profile and library guard as video progress.
func (s *Store) GetMediaFlags(ctx context.Context, session DeviceSession, unlock, item string, now time.Time) (MediaFlags, error) {
	var out MediaFlags
	args, err := videoProgressArgs(session, unlock, item, now)
	if err != nil {
		return out, err
	}
	err = s.db.QueryRowContext(ctx, s.q(`SELECT COALESCE(flags.favorite,?),COALESCE(flags.watchlist,?)`+
		videoProgressFrom+` LEFT JOIN profile_media_flags flags ON flags.profile_id=selected.profile_id AND flags.media_item_id=i.id `+
		videoProgressWhere), append([]any{false, false}, args...)...).Scan(&out.Favorite, &out.Watchlist)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrLibraryNotFound
	}
	return out, err
}

func (s *Store) PutMediaFlags(ctx context.Context, session DeviceSession, unlock, item string, flags MediaFlags, now time.Time) error {
	args, err := videoProgressArgs(session, unlock, item, now)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO profile_media_flags(profile_id,media_item_id,favorite,watchlist,updated_at)
		SELECT selected.profile_id,i.id,?,?,?`+videoProgressFrom+videoProgressWhere+`
		ON CONFLICT(profile_id,media_item_id) DO UPDATE SET
			favorite=excluded.favorite, watchlist=excluded.watchlist, updated_at=excluded.updated_at
	`), append([]any{flags.Favorite, flags.Watchlist, timeArg(now)}, args...)...)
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
