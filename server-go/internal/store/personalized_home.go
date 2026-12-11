package store

import (
	"context"
	"time"
)

type HomeVideo struct {
	CatalogItem
	Position    int64  `json:"position"`
	Completed   bool   `json:"completed"`
	SeriesTitle string `json:"series_title,omitempty"`
}

type PersonalizedHome struct {
	Resume    []HomeVideo `json:"resume"`
	Recent    []HomeVideo `json:"recent"`
	Favorites []HomeVideo `json:"favorites"`
	Watchlist []HomeVideo `json:"watchlist"`
}

// Read only playable indexed videos and the currently unlocked profile's
// progress. The selected profile is resolved by its opaque unlock, never an ID
// provided by the caller. Reuse the catalogue's live visibility guard.
func (s *Store) GetPersonalizedHome(ctx context.Context, session DeviceSession, unlock string, limit int, now time.Time) (PersonalizedHome, error) {
	out := PersonalizedHome{Resume: []HomeVideo{}, Recent: []HomeVideo{}, Favorites: []HomeVideo{}, Watchlist: []HomeVideo{}}
	if limit < 1 || limit > 20 {
		return out, ErrLibraryInvalid
	}
	args, err := catalogArgs(session, unlock, now)
	if err != nil {
		return out, err
	}
	guardArgs := args[3:]
	var allowed bool
	if err := s.db.QueryRowContext(ctx, s.q("SELECT "+catalogProfileGuard), guardArgs...).Scan(&allowed); err != nil {
		return out, err
	}
	if !allowed {
		return out, ErrSessionDenied
	}
	base := "SELECT " + catalogItemColumns + `,COALESCE(h.position,0),COALESCE(h.completed,?),
		COALESCE((SELECT series.title FROM media_items season
			JOIN media_items series ON series.id=season.parent_id AND series.library_id=i.library_id AND series.kind='series'
			WHERE season.id=i.parent_id AND season.library_id=i.library_id AND season.kind='season'), '')
	` + catalogItemFrom + `
		JOIN profile_unlocks selected ON selected.token_hash=? AND selected.session_id=? AND selected.user_id=?
		LEFT JOIN profile_progress h ON h.profile_id=selected.profile_id AND h.media_item_id=i.id
		LEFT JOIN profile_media_flags flags ON flags.profile_id=selected.profile_id AND flags.media_item_id=i.id
	` + catalogItemWhere + `
		AND g.can_play=? AND l.universe='video'
		AND ((l.media_type='movies' AND i.kind='movie') OR (l.media_type='series' AND i.kind='episode'))
		AND EXISTS (SELECT 1 FROM media_files f WHERE f.media_item_id=i.id AND f.missing_since IS NULL)
	`
	common := append([]any{false, args[3], session.ID, session.UserID}, args...)
	common = append(common, true)
	load := func(shelf string) ([]HomeVideo, error) {
		items := []HomeVideo{}
		query := base
		params := append([]any{}, common...)
		if shelf == "resume" {
			query += " AND h.position>0 AND h.completed=? ORDER BY h.updated_at DESC, i.id DESC LIMIT ?"
			params = append(params, false, limit)
		} else if shelf == "favorites" || shelf == "watchlist" {
			column := "favorite"
			if shelf == "watchlist" {
				column = "watchlist"
			}
			match := "CAST(json_extract(i.external_ids,'$.tmdb') AS TEXT)=CAST(saved.tmdb_id AS TEXT)"
			if s.dialect == Postgres {
				match = "(i.external_ids->>'tmdb')=CAST(saved.tmdb_id AS TEXT)"
			}
			query += " AND flags." + column + "=? AND NOT EXISTS (SELECT 1 FROM profile_saved_movies saved WHERE saved.profile_id=selected.profile_id AND i.kind='movie' AND " + match + ") ORDER BY flags.updated_at DESC, i.id DESC LIMIT ?"
			params = append(params, true, limit)
		} else {
			query += " ORDER BY i.added_at DESC, i.id DESC LIMIT ?"
			params = append(params, limit)
		}
		rows, err := s.db.QueryContext(ctx, s.q(query), params...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var video HomeVideo
			video.CatalogItem, err = readCatalogItem(rows, &video.Position, &video.Completed, &video.SeriesTitle)
			if err != nil {
				return nil, err
			}
			items = append(items, video)
		}
		return items, rows.Err()
	}
	out.Resume, err = load("resume")
	if err != nil {
		return PersonalizedHome{}, err
	}
	out.Recent, err = load("recent")
	if err != nil {
		return PersonalizedHome{}, err
	}
	out.Favorites, err = load("favorites")
	if err != nil {
		return PersonalizedHome{}, err
	}
	out.Watchlist, err = load("watchlist")
	if err != nil {
		return PersonalizedHome{}, err
	}
	// The unlock may be revoked while the two shelves are assembled.
	if err := s.db.QueryRowContext(ctx, s.q("SELECT "+catalogProfileGuard), guardArgs...).Scan(&allowed); err != nil {
		return PersonalizedHome{}, err
	}
	if !allowed {
		return PersonalizedHome{}, ErrSessionDenied
	}
	return out, nil
}
