package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"
)

type PlaybackFile struct {
	ID, ItemID, LibraryID, Path string
	Size                        int64
	Roots                       []string
}

// PlaybackFileFor checks the live profile, account, device and library grant.
// An optional file ID pins a session to its originally selected version.
func (s *Store) PlaybackFileFor(ctx context.Context, session DeviceSession, unlock, itemID, fileID string, now time.Time) (PlaybackFile, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return PlaybackFile{}, ErrSessionDenied
	}
	return s.playbackFileForDigest(ctx, session, digest, itemID, fileID, now, now)
}

// PlaybackFileForGrant is only for a server-issued, bounded playback grant.
// The original unlock must still exist and must have been valid at issuance.
// Account, device, session, profile age and library rights are checked at now.
func (s *Store) PlaybackFileForGrant(ctx context.Context, session DeviceSession, digest, itemID, fileID string, issued, now time.Time) (PlaybackFile, error) {
	if issued.After(now) || !now.Before(issued.Add(4*time.Hour)) || fileID == "" {
		return PlaybackFile{}, ErrSessionDenied
	}
	return s.playbackFileForDigest(ctx, session, digest, itemID, fileID, issued, now)
}

func (s *Store) playbackFileForDigest(ctx context.Context, session DeviceSession, digest, itemID, fileID string, unlockAt, now time.Time) (PlaybackFile, error) {
	var f PlaybackFile
	q := `SELECT f.id,i.id,l.id,f.path,f.size_bytes
	FROM media_files f JOIN media_items i ON i.id=f.media_item_id
	JOIN libraries l ON l.id=i.library_id JOIN library_grants g ON g.library_id=l.id
	WHERE g.user_id=? AND g.can_play=? AND l.enabled=? AND l.is_restricted=?
	AND l.universe='video' AND ((l.media_type='movies' AND i.kind='movie') OR (l.media_type='series' AND i.kind='episode'))
	AND f.missing_since IS NULL AND i.id=? AND ` + catalogProfileGuard
	args := []any{session.UserID, true, true, false, itemID, digest, session.ID, session.UserID, timeArg(unlockAt), timeArg(now), timeArg(now)}
	if fileID != "" {
		q += " AND f.id=?"
		args = append(args, fileID)
	}
	q += " ORDER BY f.id LIMIT 1"
	err := s.db.QueryRowContext(ctx, s.q(q), args...).Scan(&f.ID, &f.ItemID, &f.LibraryID, &f.Path, &f.Size)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaybackFile{}, ErrLibraryNotFound
	}
	if err != nil {
		return PlaybackFile{}, err
	}
	rows, err := s.db.QueryContext(ctx, s.q("SELECT path FROM library_paths WHERE library_id=? ORDER BY path"), f.LibraryID)
	if err != nil {
		return PlaybackFile{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return PlaybackFile{}, err
		}
		rel, err := filepath.Rel(root, f.Path)
		if err == nil && rel != "." && filepath.IsLocal(rel) {
			f.Roots = append(f.Roots, root)
		}
	}
	if err := rows.Err(); err != nil {
		return PlaybackFile{}, err
	}
	if len(f.Roots) == 0 {
		return PlaybackFile{}, ErrLibraryNotFound
	}
	return f, nil
}
