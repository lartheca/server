package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Profile struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	IsMain      bool    `json:"is_main"`
	PINRequired bool    `json:"pin_required"`
	MaxAge      *int    `json:"max_age"`
	Avatar      *string `json:"avatar"`
}

func (s *Store) ListProfiles(ctx context.Context, userID string) ([]Profile, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id, name, is_main, pin_hash IS NOT NULL, max_age, avatar FROM profiles WHERE user_id = ? ORDER BY position, id`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Profile, 0)
	for rows.Next() {
		var p Profile
		if err := rows.Scan(&p.ID, &p.Name, &p.IsMain, &p.PINRequired, &p.MaxAge, &p.Avatar); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProfilePINHash returns a credential only for a profile owned by the account.
func (s *Store) ProfilePINHash(ctx context.Context, userID, profileID string) (string, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT COALESCE(pin_hash, '') FROM profiles WHERE user_id = ? AND id = ?`), userID, profileID).Scan(&hash)
	return hash, err
}

// IssueProfileUnlock requires prior PIN verification by the caller.
func (s *Store) IssueProfileUnlock(ctx context.Context, session DeviceSession, profileID, verifiedHash string, now time.Time) (string, time.Time, error) {
	expires := profileUnlockDeadline(session, now)
	if !expires.After(now) {
		return "", time.Time{}, ErrSessionDenied
	}
	token, digest := NewOpaqueToken()
	r, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO profile_unlocks(id, session_id, user_id, profile_id, token_hash, expires_at)
		SELECT ?, x.id, x.user_id, p.id, ?, ?
		FROM device_sessions x JOIN profiles p ON p.user_id = x.user_id
		JOIN devices d ON d.id = x.device_id JOIN users u ON u.id = x.user_id
		WHERE x.id = ? AND x.user_id = ? AND p.id = ? AND COALESCE(p.pin_hash, '') = ?
		  AND x.revoked_at IS NULL AND x.expires_at > ?
		  AND d.status = 'approved' AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		  AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
	`), NewID(), digest, timeArg(expires), session.ID, session.UserID, profileID, verifiedHash, timeArg(now), timeArg(now))
	if err != nil {
		return "", time.Time{}, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return "", time.Time{}, err
	}
	if n != 1 {
		return "", time.Time{}, ErrSessionDenied
	}
	return token, expires, nil
}

// ResolveMainUnlock validates an unlock against the current session and an
// eligible main profile. Account permissions are checked again by mutations.
func (s *Store) ResolveMainUnlock(ctx context.Context, session DeviceSession, token string, now time.Time) error {
	digest, err := OpaqueTokenDigest(token)
	if err != nil {
		return ErrSessionDenied
	}
	var id string
	err = s.db.QueryRowContext(ctx, s.q(`
		SELECT p.id FROM profile_unlocks k JOIN profiles p ON p.id = k.profile_id AND p.user_id = k.user_id
		JOIN device_sessions x ON x.id = k.session_id AND x.user_id = k.user_id
		JOIN devices d ON d.id = x.device_id JOIN users u ON u.id = x.user_id
		WHERE k.token_hash = ? AND k.session_id = ? AND k.user_id = ?
		  AND k.expires_at > ? AND p.is_main = ? AND (u.is_admin = false OR p.pin_hash IS NOT NULL)
		  AND x.revoked_at IS NULL AND x.expires_at > ?
		  AND d.status = 'approved' AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		  AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
	`), digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), timeArg(now)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSessionDenied
	}
	return err
}

// UpdateProfileAvatar authorizes and updates the owned profile in one SQL statement.
func (s *Store) UpdateProfileAvatar(ctx context.Context, session DeviceSession, unlock, profileID, avatar string, now time.Time) error {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrSessionDenied
	}
	switch avatar {
	case "default", "cat", "dog", "rabbit", "bird", "robot", "fox", "bear", "owl", "panda", "astronaut", "dinosaur":
	default:
		return errors.New("store: invalid avatar")
	}
	result, err := s.db.ExecContext(ctx, s.q(`
		UPDATE profiles SET avatar = ?
		WHERE id = ? AND user_id = ?
		  AND EXISTS (
		    SELECT 1 FROM profile_unlocks k
		    JOIN profiles p ON p.id = k.profile_id AND p.user_id = k.user_id
		    JOIN device_sessions x ON x.id = k.session_id AND x.user_id = k.user_id
		    JOIN devices d ON d.id = x.device_id JOIN users u ON u.id = x.user_id
		    WHERE k.token_hash = ? AND k.session_id = ? AND k.user_id = ?
		      AND k.expires_at > ? AND p.is_main = ? AND (u.is_admin = false OR p.pin_hash IS NOT NULL)
		      AND x.revoked_at IS NULL AND x.expires_at > ?
		      AND d.status = 'approved' AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		      AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
		  )
	`), avatar, profileID, session.UserID, digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), timeArg(now))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrSessionDenied
	}
	return nil
}

// Profile unlocks have a rolling inactivity window, bounded by the device session.
const profileUnlockIdle = 4 * time.Hour

func profileUnlockDeadline(session DeviceSession, now time.Time) time.Time {
	expires := now.Add(profileUnlockIdle).UTC().Truncate(time.Millisecond)
	if session.ExpiresAt.Before(expires) {
		expires = session.ExpiresAt
	}
	return expires
}

// RenewProfileUnlock extends only a currently valid unlock for the same
// approved device session and profile. Expired or revoked tokens stay invalid.
func (s *Store) RenewProfileUnlock(ctx context.Context, session DeviceSession, unlock string, now time.Time) (time.Time, error) {
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return time.Time{}, err
	}
	expires := profileUnlockDeadline(session, now)
	if !expires.After(now) {
		return time.Time{}, ErrSessionDenied
	}
	digest := args[0]
	result, err := s.db.ExecContext(ctx, s.q(`UPDATE profile_unlocks SET expires_at=?
		WHERE token_hash=? AND session_id=? AND user_id=? AND expires_at>?
		AND profile_id IN (`+ownProfileLanguageGuard+`)`),
		append([]any{timeArg(expires), digest, session.ID, session.UserID, timeArg(now)}, args...)...)
	if err != nil {
		return time.Time{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return time.Time{}, err
	}
	if n != 1 {
		return time.Time{}, ErrSessionDenied
	}
	return expires, nil
}
