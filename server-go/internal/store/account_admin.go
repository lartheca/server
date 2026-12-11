package store

import (
	"context"
	"database/sql"
	"time"
)

type ManagedAccount struct {
	ID                string     `json:"id"`
	Email             string     `json:"email"`
	DisplayName       string     `json:"display_name"`
	IsAdmin           bool       `json:"is_admin"`
	CanApproveDevices bool       `json:"can_approve_devices"`
	Status            string     `json:"status"`
	ProfileCount      int        `json:"profile_count"`
	ExpiresAt         *time.Time `json:"expires_at"`
	Disabled          bool       `json:"disabled"`
}

type ManagedAccountPage struct {
	Accounts   []ManagedAccount `json:"accounts"`
	NextCursor *string          `json:"next_cursor"`
}

// ListManagedAccounts checks the administrator's live authorization and reads
// the account page in a single transaction. No credential material is selected.
func (s *Store) ListManagedAccounts(ctx context.Context, session DeviceSession, unlock, after string, now time.Time) (ManagedAccountPage, error) {
	out := ManagedAccountPage{Accounts: make([]ManagedAccount, 0)}
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return out, ErrAppearanceDenied
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var allowed bool
		err := tx.QueryRowContext(ctx, s.q(`
			SELECT EXISTS (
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
		`), digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), true, timeArg(now)).Scan(&allowed)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrAppearanceDenied
		}
		rows, err := tx.QueryContext(ctx, s.q(`
			SELECT u.id, u.username, u.display_name, u.is_admin, u.can_approve_devices,
				CASE WHEN u.disabled_at IS NOT NULL THEN 'disabled'
				     WHEN u.expires_at IS NOT NULL AND u.expires_at <= ? THEN 'expired'
				     ELSE 'active' END,
				(SELECT count(*) FROM profiles p WHERE p.user_id = u.id), COALESCE(u.expires_at, ?), u.expires_at IS NOT NULL, u.disabled_at IS NOT NULL
			FROM users u WHERE u.id > ? ORDER BY u.id LIMIT 101
		`), timeArg(now), timeArg(now), after)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a ManagedAccount
			var expiry time.Time
			var hasExpiry bool
			if err := rows.Scan(&a.ID, &a.Email, &a.DisplayName, &a.IsAdmin, &a.CanApproveDevices, &a.Status, &a.ProfileCount, dbTime{&expiry}, &hasExpiry, &a.Disabled); err != nil {
				return err
			}
			if hasExpiry {
				a.ExpiresAt = &expiry
			}
			out.Accounts = append(out.Accounts, a)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out.Accounts) > 100 {
			out.Accounts = out.Accounts[:100]
			cursor := out.Accounts[99].ID
			out.NextCursor = &cursor
		}
		return nil
	})
	return out, err
}

// UpdateManagedAccount changes ordinary accounts only and invalidates their
// sessions and outstanding targeted tickets in the same transaction.
func (s *Store) UpdateManagedAccount(ctx context.Context, session DeviceSession, unlock, target string, disabled, approve bool, expires *time.Time, now time.Time) error {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrAppearanceDenied
	}
	var expiry, disabledAt any
	if expires != nil {
		expiry = timeArg(*expires)
	}
	if disabled {
		disabledAt = timeArg(now)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.q(`
			UPDATE users SET disabled_at = ?, can_approve_devices = ?, expires_at = ?
			WHERE id = ? AND is_admin = false
			AND EXISTS (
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
		`), disabledAt, approve, expiry, target, digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), true, timeArg(now))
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
		if _, err := tx.ExecContext(ctx, s.q("UPDATE device_sessions SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL"), timeArg(now), target); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.q("DELETE FROM profile_unlocks WHERE user_id = ?"), target); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.q("UPDATE tickets SET revoked_at = ? WHERE target_user_id = ? AND revoked_at IS NULL"), timeArg(now), target)
		return err
	})
}
