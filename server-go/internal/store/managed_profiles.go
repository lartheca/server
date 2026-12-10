package store

import (
	"context"
	"database/sql"
	"time"
)

// The administrator must have a live device session and a PIN-protected
// main-profile unlock. Never expose PIN hashes or session material.
const managedProfileAdminGuard = `
	EXISTS (
		SELECT 1 FROM profile_unlocks k
		JOIN profiles p ON p.id = k.profile_id AND p.user_id = k.user_id
		JOIN device_sessions x ON x.id = k.session_id AND x.user_id = k.user_id
		JOIN devices d ON d.id = x.device_id JOIN users u ON u.id = x.user_id
		WHERE k.token_hash = ? AND k.session_id = ? AND k.user_id = ?
		AND k.expires_at > ? AND p.is_main = ? AND p.pin_hash IS NOT NULL
		AND x.revoked_at IS NULL AND x.expires_at > ?
		AND d.status = 'approved' AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		AND u.is_admin = ? AND u.disabled_at IS NULL
		AND (u.expires_at IS NULL OR u.expires_at > ?)
	)
`

func managedProfileAdminArgs(session DeviceSession, digest string, now time.Time) []any {
	return []any{digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), true, timeArg(now)}
}

// ListManagedProfiles returns only profile metadata for the selected account.
func (s *Store) ListManagedProfiles(ctx context.Context, session DeviceSession, unlock, accountID string, now time.Time) ([]Profile, error) {
	out := make([]Profile, 0)
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return out, ErrAppearanceDenied
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var allowed bool
		args := append([]any{accountID}, managedProfileAdminArgs(session, digest, now)...)
		err := tx.QueryRowContext(ctx, s.q("SELECT EXISTS (SELECT 1 FROM users WHERE id = ?) AND "+managedProfileAdminGuard), args...).Scan(&allowed)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrAppearanceDenied
		}
		// Check authorization again in the read statement itself.
		rows, err := tx.QueryContext(ctx, s.q(`
			SELECT id, name, is_main, pin_hash IS NOT NULL, max_age, avatar
			FROM profiles WHERE user_id = ? AND `+managedProfileAdminGuard+`
			ORDER BY position, id`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Profile
			if err := rows.Scan(&p.ID, &p.Name, &p.IsMain, &p.PINRequired, &p.MaxAge, &p.Avatar); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// UpdateManagedProfileAge changes only the age policy of a secondary profile
// on an ordinary account. It cannot change PINs, identities or admin profiles.
func (s *Store) UpdateManagedProfileAge(ctx context.Context, session DeviceSession, unlock, accountID, profileID string, maxAge *int, now time.Time) error {
	if maxAge != nil && (*maxAge < 0 || *maxAge > 21) {
		return ErrAppearanceDenied
	}
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrAppearanceDenied
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		args := append([]any{maxAge, profileID, accountID}, managedProfileAdminArgs(session, digest, now)...)
		result, err := tx.ExecContext(ctx, s.q(`
			UPDATE profiles SET max_age = ?
			WHERE id = ? AND user_id = ? AND is_main = false
			AND EXISTS (SELECT 1 FROM users target WHERE target.id = profiles.user_id AND target.is_admin = false)
			AND `+managedProfileAdminGuard), args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrAppearanceDenied
		}
		_, err = tx.ExecContext(ctx, s.q("DELETE FROM profile_unlocks WHERE profile_id = ? AND user_id = ?"), profileID, accountID)
		return err
	})
}
