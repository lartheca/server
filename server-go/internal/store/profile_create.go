package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var ErrProfileLimit = errors.New("store: profile limit reached")

func ValidProfileAvatar(avatar string) bool {
	switch avatar {
	case "default", "cat", "dog", "rabbit", "bird", "robot", "fox", "bear", "owl", "panda", "astronaut", "dinosaur":
		return true
	}
	return false
}

// CreateSecondaryProfile serializes creation per account using the account row.
// The authorization predicate is evaluated again by the insert after the lock.
func (s *Store) CreateSecondaryProfile(ctx context.Context, session DeviceSession, unlock, name, avatar, pinHash string, maxAge *int, now time.Time) (Profile, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		!ValidProfileAvatar(avatar) || (maxAge != nil && (*maxAge < 0 || *maxAge > 21)) {
		return Profile{}, errors.New("store: invalid secondary profile")
	}
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return Profile{}, ErrSessionDenied
	}
	p := Profile{ID: NewID(), Name: name, Avatar: &avatar, PINRequired: pinHash != "", MaxAge: maxAge}
	var pin any
	if pinHash != "" {
		pin = pinHash
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// A no-op write acquires the per-account lock in PostgreSQL and
		// the write lock in SQLite before checking the profile count.
		res, err := tx.ExecContext(ctx, s.q(`UPDATE users SET display_name = display_name WHERE id = ?`), session.UserID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrSessionDenied
		}
		res, err = tx.ExecContext(ctx, s.q(`
			INSERT INTO profiles(id, user_id, name, avatar, pin_hash, max_age, position)
			SELECT ?, u.id, ?, ?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM profiles WHERE user_id = u.id)
			FROM profile_unlocks k
			JOIN profiles p ON p.id = k.profile_id AND p.user_id = k.user_id
			JOIN device_sessions x ON x.id = k.session_id AND x.user_id = k.user_id
			JOIN devices d ON d.id = x.device_id JOIN users u ON u.id = x.user_id
			WHERE k.token_hash = ? AND k.session_id = ? AND k.user_id = ?
			AND k.expires_at > ? AND p.is_main = ? AND (u.is_admin = false OR p.pin_hash IS NOT NULL)
			AND x.revoked_at IS NULL AND x.expires_at > ?
			AND d.status = 'approved' AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
			AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
			AND (SELECT count(*) FROM profiles WHERE user_id = u.id) < 10
		`), p.ID, name, avatar, pin, maxAge, digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), timeArg(now))
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			// Do not disclose counts to unauthorized callers.
			var authorized bool
			err = tx.QueryRowContext(ctx, s.q(`
				SELECT EXISTS (SELECT 1 FROM profile_unlocks k
				JOIN profiles p ON p.id = k.profile_id AND p.user_id = k.user_id
				JOIN device_sessions x ON x.id = k.session_id AND x.user_id = k.user_id
				JOIN devices d ON d.id = x.device_id JOIN users u ON u.id = x.user_id
				WHERE k.token_hash = ? AND k.session_id = ? AND k.user_id = ?
				AND k.expires_at > ? AND p.is_main = ? AND (u.is_admin = false OR p.pin_hash IS NOT NULL)
				AND x.revoked_at IS NULL AND x.expires_at > ?
				AND d.status = 'approved' AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
				AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?))
			`), digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), timeArg(now)).Scan(&authorized)
			if err != nil {
				return err
			}
			if !authorized {
				return ErrSessionDenied
			}
			return ErrProfileLimit
		}
		return nil
	})
	if err != nil {
		return Profile{}, err
	}
	return p, nil
}
