package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type VisibleLibrary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Universe   string `json:"universe"`
	Restricted bool   `json:"is_restricted"`
	MediaType  string `json:"media_type"`
}

// Until local content has reliable age classifications, restricted profiles
// cannot browse it. Private libraries require a separate authorization flow.
const catalogProfileGuard = `EXISTS (
	SELECT 1 FROM profile_unlocks k
	JOIN profiles p ON p.id=k.profile_id AND p.user_id=k.user_id
	JOIN device_sessions x ON x.id=k.session_id AND x.user_id=k.user_id
	JOIN devices d ON d.id=x.device_id
	JOIN users u ON u.id=x.user_id
	WHERE k.token_hash=? AND k.session_id=? AND k.user_id=?
	AND k.expires_at>? AND p.max_age IS NULL
	AND x.revoked_at IS NULL AND x.expires_at>?
	AND d.status='approved' AND (d.locked_user_id IS NULL OR d.locked_user_id=u.id)
	AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at>?)
)`

func (s *Store) ListVisibleLibraries(ctx context.Context, session DeviceSession, unlock string, now time.Time) ([]VisibleLibrary, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return nil, ErrSessionDenied
	}
	args := []any{digest, session.ID, session.UserID, timeArg(now), timeArg(now), timeArg(now)}
	var allowed bool
	if err := s.db.QueryRowContext(ctx, s.q("SELECT "+catalogProfileGuard), args...).Scan(&allowed); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrSessionDenied
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT l.id,l.name,l.universe,l.is_restricted,l.media_type
		FROM libraries l JOIN library_grants g ON g.library_id=l.id
		WHERE g.user_id=? AND l.enabled=? AND l.is_restricted=?
		AND l.universe<>'adult' AND l.media_type IN ('movies','series','music','books','comics','manga','audiobooks')
		AND `+catalogProfileGuard+` ORDER BY l.name,l.id
	`), append([]any{session.UserID, true, false}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]VisibleLibrary, 0)
	for rows.Next() {
		var item VisibleLibrary
		if err := rows.Scan(&item.ID, &item.Name, &item.Universe, &item.Restricted, &item.MediaType); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ManagedScanLibrary authorizes access to configuration before disk traversal.
// The caller serializes scans and configuration changes within the API process.
func (s *Store) ManagedScanLibrary(ctx context.Context, session DeviceSession, unlock, id string, now time.Time) (ManagedLibrary, error) {
	items, err := s.ListManagedLibraries(ctx, session, unlock, now)
	if err != nil {
		return ManagedLibrary{}, err
	}
	for _, item := range items {
		if item.ID == id && item.Enabled && !item.Restricted && item.Universe == "video" &&
			(item.MediaType == "movies" || item.MediaType == "series") && len(item.Paths) > 0 {
			return item, nil
		}
	}
	return ManagedLibrary{}, ErrLibraryNotFound
}

// CatalogLibraryAllowed is shared by future item and playback endpoints.
func (s *Store) CatalogLibraryAllowed(ctx context.Context, session DeviceSession, unlock, id string, now time.Time) error {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrSessionDenied
	}
	var found string
	err = s.db.QueryRowContext(ctx, s.q(`
		SELECT l.id FROM libraries l JOIN library_grants g ON g.library_id=l.id
		WHERE l.id=? AND g.user_id=? AND l.enabled=? AND l.is_restricted=?
		AND l.universe<>'adult' AND l.media_type IN ('movies','series','music','books','comics','manga','audiobooks')
		AND `+catalogProfileGuard), id, session.UserID, true, false, digest, session.ID,
		session.UserID, timeArg(now), timeArg(now), timeArg(now)).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLibraryNotFound
	}
	return err
}
