package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SavedMovie struct {
	ID         int64
	Title      string
	Date       string
	PosterPath string
	MediaFlags
}

// Keep saved external titles subject to the same live ordinary library and
// profile restrictions as discovery; no local media or file is created.
const savedMovieProfile = ownProfileLanguageGuard + ` AND p.max_age IS NULL
	AND EXISTS (SELECT 1 FROM libraries l JOIN library_grants g ON g.library_id=l.id
	WHERE g.user_id=p.user_id AND l.enabled=true AND l.is_restricted=false
	AND l.universe='video' AND l.media_type='movies')`

func (s *Store) GetSavedMovieFlags(ctx context.Context, session DeviceSession, unlock string, id int64, now time.Time) (MediaFlags, error) {
	var flags MediaFlags
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return flags, err
	}
	var saved bool
	err = s.db.QueryRowContext(ctx, s.q(`SELECT COALESCE(m.favorite,false),COALESCE(m.watchlist,false),m.tmdb_id IS NOT NULL
		FROM profiles p LEFT JOIN profile_saved_movies m ON m.profile_id=p.id AND m.tmdb_id=?
		WHERE p.id IN (`+savedMovieProfile+`)`), append([]any{id}, args...)...).Scan(&flags.Favorite, &flags.Watchlist, &saved)
	if errors.Is(err, sql.ErrNoRows) {
		return flags, ErrSessionDenied
	}
	if err != nil || saved {
		return flags, err
	}
	// Preserve favorites already saved against a local movie before this API.
	item, err := s.FindPlayableTMDBMovie(ctx, session, unlock, id, now)
	if errors.Is(err, ErrLibraryNotFound) {
		return flags, nil
	}
	if err != nil {
		return flags, err
	}
	return s.GetMediaFlags(ctx, session, unlock, item.ID, now)
}

func (s *Store) PutSavedMovie(ctx context.Context, session DeviceSession, unlock string, movie SavedMovie, now time.Time) error {
	if movie.ID <= 0 || movie.ID > 2147483647 || movie.Title == "" || len(movie.Title) > 1024 || len(movie.Date) > 32 || len(movie.PosterPath) > 256 {
		return ErrLibraryInvalid
	}
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, s.q(`INSERT INTO profile_saved_movies(profile_id,tmdb_id,title,release_date,poster_path,favorite,watchlist,updated_at)
		SELECT p.id,?,?,?,?,?,?,? FROM profiles p WHERE p.id IN (`+savedMovieProfile+`)
		ON CONFLICT(profile_id,tmdb_id) DO UPDATE SET title=excluded.title,
		release_date=excluded.release_date,poster_path=excluded.poster_path,
		favorite=excluded.favorite,watchlist=excluded.watchlist,updated_at=excluded.updated_at`),
		append([]any{movie.ID, movie.Title, movie.Date, movie.PosterPath, movie.Favorite, movie.Watchlist, timeArg(now)}, args...)...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrSessionDenied
	}
	return err
}

func (s *Store) ListSavedMovies(ctx context.Context, session DeviceSession, unlock string, limit int, now time.Time) ([]SavedMovie, error) {
	out := []SavedMovie{}
	if limit < 1 || limit > 20 {
		return out, ErrLibraryInvalid
	}
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return out, err
	}
	// Bound each shelf separately so one type of saved title cannot starve the other.
	for _, column := range []string{"favorite", "watchlist"} {
		rows, err := s.db.QueryContext(ctx, s.q(`SELECT tmdb_id,title,release_date,poster_path,favorite,watchlist
			FROM profile_saved_movies WHERE profile_id IN (`+savedMovieProfile+`) AND `+column+
			`=true ORDER BY updated_at DESC,tmdb_id LIMIT ?`), append(append([]any{}, args...), limit)...)
		if err != nil {
			return nil, err
		}
		seen := map[int64]bool{}
		for _, movie := range out {
			seen[movie.ID] = true
		}
		for rows.Next() {
			var movie SavedMovie
			if err := rows.Scan(&movie.ID, &movie.Title, &movie.Date, &movie.PosterPath, &movie.Favorite, &movie.Watchlist); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[movie.ID] {
				out = append(out, movie)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
