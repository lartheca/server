package store

import (
	"context"
	"time"
)

type OwnSession struct {
	ID         string    `json:"id"`
	DeviceName string    `json:"device_name"`
	Platform   string    `json:"platform"`
	Current    bool      `json:"current"`
	ExpiresAt  time.Time `json:"expires_at"`
}

const ownSessionGuard = `EXISTS (
	SELECT 1 FROM profile_unlocks k
	JOIN profiles p ON p.id=k.profile_id AND p.user_id=k.user_id
	JOIN device_sessions a ON a.id=k.session_id AND a.user_id=k.user_id
	JOIN devices b ON b.id=a.device_id
	JOIN users u ON u.id=a.user_id
	WHERE k.token_hash=? AND a.id=? AND a.user_id=?
	AND k.expires_at>? AND p.is_main=true
	AND (u.is_admin=false OR p.pin_hash IS NOT NULL)
	AND a.revoked_at IS NULL AND a.expires_at>?
	AND b.status='approved' AND (b.locked_user_id IS NULL OR b.locked_user_id=u.id)
	AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at>?)
)`

func ownSessionArgs(session DeviceSession, unlock string, now time.Time) ([]any, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return nil, ErrSessionDenied
	}
	return []any{digest, session.ID, session.UserID, timeArg(now), timeArg(now), timeArg(now)}, nil
}

func (s *Store) ListOwnSessions(ctx context.Context, session DeviceSession, unlock string, now time.Time) ([]OwnSession, error) {
	args, err := ownSessionArgs(session, unlock, now)
	if err != nil {
		return nil, err
	}
	if err := s.ResolveMainUnlock(ctx, session, unlock, now); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT x.id, d.name, d.platform, x.id=?, x.expires_at
		FROM device_sessions x JOIN devices d ON d.id=x.device_id
		WHERE x.user_id=? AND x.revoked_at IS NULL AND x.expires_at>?
		AND d.status='approved' AND (d.locked_user_id IS NULL OR d.locked_user_id=x.user_id)
		AND `+ownSessionGuard+`
		ORDER BY (x.id=?) DESC, x.created_at DESC, x.id LIMIT 200
	`), append(append([]any{session.ID, session.UserID, timeArg(now)}, args...), session.ID)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]OwnSession, 0)
	for rows.Next() {
		var item OwnSession
		if err := rows.Scan(&item.ID, &item.DeviceName, &item.Platform, &item.Current, dbTime{&item.ExpiresAt}); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// RevokeOwnSession leaves device approval and other accounts untouched.
func (s *Store) RevokeOwnSession(ctx context.Context, session DeviceSession, unlock, target string, now time.Time) error {
	if target == session.ID {
		return ErrSessionDenied
	}
	args, err := ownSessionArgs(session, unlock, now)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, s.q(`
		UPDATE device_sessions SET revoked_at=?
		WHERE id=? AND user_id=? AND revoked_at IS NULL AND expires_at>?
		AND `+ownSessionGuard), append([]any{timeArg(now), target, session.UserID, timeArg(now)}, args...)...)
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
	if _, err := tx.ExecContext(ctx, s.q("DELETE FROM profile_unlocks WHERE session_id=? AND user_id=?"), target, session.UserID); err != nil {
		return err
	}
	return tx.Commit()
}
