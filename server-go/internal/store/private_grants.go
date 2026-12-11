package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type PrivateAccess struct {
	AccountAllowed bool     `json:"account_allowed"`
	ProfileAllowed bool     `json:"profile_allowed"`
	CanManage      bool     `json:"can_manage"`
	Profiles       []string `json:"profiles,omitempty"`
}

const privateMainGuard = "SELECT id FROM profiles WHERE id IN (" + ownProfileLanguageGuard + ") AND is_main=true AND pin_hash IS NOT NULL AND max_age IS NULL"

func (s *Store) PrivateAccess(ctx context.Context, session DeviceSession, unlock string, now time.Time) (PrivateAccess, error) {
	out := PrivateAccess{Profiles: []string{}}
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return out, err
	}
	err = s.db.QueryRowContext(ctx, s.q(`SELECT
		EXISTS (SELECT 1 FROM private_account_grants a WHERE a.user_id=p.user_id),
		EXISTS (SELECT 1 FROM private_profile_grants g WHERE g.profile_id=p.id AND g.user_id=p.user_id)
			AND p.pin_hash IS NOT NULL AND p.max_age IS NULL,
		p.is_main AND p.pin_hash IS NOT NULL AND p.max_age IS NULL
		FROM profiles p WHERE p.id IN (`+ownProfileLanguageGuard+`)`), args...).Scan(&out.AccountAllowed, &out.ProfileAllowed, &out.CanManage)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrSessionDenied
	}
	if err != nil {
		return out, err
	}
	out.ProfileAllowed = out.ProfileAllowed && out.AccountAllowed
	out.CanManage = out.CanManage && out.AccountAllowed
	if !out.CanManage {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT g.profile_id FROM private_profile_grants g
		JOIN profiles p ON p.id=g.profile_id AND p.user_id=g.user_id
		WHERE g.user_id=? AND p.pin_hash IS NOT NULL AND p.max_age IS NULL
		AND EXISTS (`+privateMainGuard+`) ORDER BY g.profile_id`), append([]any{session.UserID}, args...)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return out, err
		}
		out.Profiles = append(out.Profiles, id)
	}
	return out, rows.Err()
}

func (s *Store) PrivateAccountAllowed(ctx context.Context, session DeviceSession, unlock, userID string, now time.Time) (bool, error) {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return false, err
	}
	var allowed bool
	err = s.db.QueryRowContext(ctx, s.q("SELECT EXISTS (SELECT 1 FROM private_account_grants WHERE user_id=?) WHERE "+providerAdminGuard), append([]any{userID}, args...)...).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrAppearanceDenied
	}
	return allowed, err
}

func (s *Store) SetPrivateAccount(ctx context.Context, session DeviceSession, unlock, userID string, allowed bool, now time.Time) error {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var authorized bool
		if err := tx.QueryRowContext(ctx, s.q("SELECT "+providerAdminGuard), args...).Scan(&authorized); err != nil {
			return err
		}
		if !authorized {
			return ErrAppearanceDenied
		}
		if allowed {
			_, err = tx.ExecContext(ctx, s.q(`INSERT INTO private_account_grants(user_id)
				SELECT id FROM users WHERE id=? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>?) AND `+providerAdminGuard+
				" ON CONFLICT(user_id) DO NOTHING"), append([]any{userID, timeArg(now)}, args...)...)
		} else {
			_, err = tx.ExecContext(ctx, s.q("DELETE FROM private_account_grants WHERE user_id=? AND "+providerAdminGuard), append([]any{userID}, args...)...)
		}
		return err
	})
}

func (s *Store) SetPrivateProfile(ctx context.Context, session DeviceSession, unlock, profileID string, allowed bool, now time.Time) error {
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Serialize changes with account revocation; no grant may survive removal
		// of the parent account authorization.
		result, err := tx.ExecContext(ctx, s.q("UPDATE private_account_grants SET user_id=user_id WHERE user_id=? AND EXISTS ("+privateMainGuard+")"), append([]any{session.UserID}, args...)...)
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
		if !allowed {
			_, err := tx.ExecContext(ctx, s.q("DELETE FROM private_profile_grants WHERE profile_id=? AND user_id=? AND EXISTS ("+privateMainGuard+")"), append([]any{profileID, session.UserID}, args...)...)
			return err
		}
		result, err = tx.ExecContext(ctx, s.q(`INSERT INTO private_profile_grants(profile_id,user_id)
			SELECT id,user_id FROM profiles WHERE id=? AND user_id=? AND pin_hash IS NOT NULL
			AND max_age IS NULL AND EXISTS (`+privateMainGuard+`) ON CONFLICT(profile_id) DO UPDATE SET user_id=excluded.user_id`), append([]any{profileID, session.UserID}, args...)...)
		if err != nil {
			return err
		}
		n, err = result.RowsAffected()
		if err == nil && n != 1 {
			return ErrSessionDenied
		}
		return err
	})
}
