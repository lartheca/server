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

// secondaryProfileGuard is shared by edits and deletion. The target must belong
// to the same account as the active main-profile unlock.
const secondaryProfileGuard = `
	WHERE id = ? AND user_id = ? AND is_main = false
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
	)`

func secondaryProfileArgs(session DeviceSession, digest, profileID string, now time.Time) []any {
	return []any{profileID, session.UserID, digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), timeArg(now)}
}

// UpdateSecondaryProfile preserves the PIN if pinHash is nil. An empty
// supplied hash removes the PIN. All existing target unlocks are invalidated.
func (s *Store) UpdateSecondaryProfile(ctx context.Context, session DeviceSession, unlock, profileID, name, avatar string, pinHash *string, maxAge *int, now time.Time) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		!ValidProfileAvatar(avatar) || (maxAge != nil && (*maxAge < 0 || *maxAge > 21)) {
		return errors.New("store: invalid secondary profile")
	}
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrSessionDenied
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		query := "UPDATE profiles SET name = ?, avatar = ?, max_age = ?"
		args := []any{name, avatar, maxAge}
		if pinHash != nil {
			query += ", pin_hash = ?"
			var pin any
			if *pinHash != "" {
				pin = *pinHash
			}
			args = append(args, pin)
		}
		args = append(args, secondaryProfileArgs(session, digest, profileID, now)...)
		result, err := tx.ExecContext(ctx, s.q(query+secondaryProfileGuard), args...)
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
		if _, err := tx.ExecContext(ctx, s.q("DELETE FROM profile_unlocks WHERE profile_id = ? AND user_id = ?"), profileID, session.UserID); err != nil {
			return err
		}
		// Do not silently restore a private grant after a profile becomes
		// ineligible or its PIN is changed. The main profile must reauthorize.
		if pinHash != nil || maxAge != nil {
			_, err = tx.ExecContext(ctx, s.q("DELETE FROM private_profile_grants WHERE profile_id=? AND user_id=?"), profileID, session.UserID)
			return err
		}
		return nil
	})
}

// DeleteSecondaryProfile relies on foreign-key cascades to remove progress
// and unlocks. Main profiles and profiles of other accounts cannot be deleted.
func (s *Store) DeleteSecondaryProfile(ctx context.Context, session DeviceSession, unlock, profileID string, now time.Time) error {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrSessionDenied
	}
	result, err := s.db.ExecContext(ctx, s.q("DELETE FROM profiles"+secondaryProfileGuard), secondaryProfileArgs(session, digest, profileID, now)...)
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
