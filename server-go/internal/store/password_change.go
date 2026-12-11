package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// OwnPasswordHash is internal to authentication; never serialize its result.
func (s *Store) OwnPasswordHash(ctx context.Context, session DeviceSession, unlock string, now time.Time) (string, error) {
	args, err := ownSessionArgs(session, unlock, now)
	if err != nil {
		return "", err
	}
	var hash string
	err = s.db.QueryRowContext(ctx, s.q("SELECT password_hash FROM users WHERE id=? AND "+ownSessionGuard), append([]any{session.UserID}, args...)...).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSessionDenied
	}
	return hash, err
}

// ChangeOwnPassword compares the verified hash again at the point of mutation.
func (s *Store) ChangeOwnPassword(ctx context.Context, session DeviceSession, unlock, oldHash, newHash string, now time.Time) error {
	if oldHash == "" || newHash == "" || oldHash == newHash {
		return ErrSessionDenied
	}
	args, err := ownSessionArgs(session, unlock, now)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.q("UPDATE users SET password_hash=? WHERE id=? AND password_hash=? AND "+ownSessionGuard), append([]any{newHash, session.UserID, oldHash}, args...)...)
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
		if _, err := tx.ExecContext(ctx, s.q("UPDATE device_sessions SET revoked_at=? WHERE user_id=? AND id<>? AND revoked_at IS NULL"), timeArg(now), session.UserID, session.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.q("DELETE FROM profile_unlocks WHERE user_id=? AND session_id<>?"), session.UserID, session.ID)
		return err
	})
}
