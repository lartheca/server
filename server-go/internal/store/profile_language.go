package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const ownProfileLanguageGuard = `SELECT p.id FROM profile_unlocks k
	JOIN profiles p ON p.id=k.profile_id AND p.user_id=k.user_id
	JOIN device_sessions x ON x.id=k.session_id AND x.user_id=k.user_id
	JOIN devices d ON d.id=x.device_id JOIN users u ON u.id=x.user_id
	WHERE k.token_hash=? AND k.session_id=? AND k.user_id=?
	AND k.expires_at>? AND x.revoked_at IS NULL AND x.expires_at>?
	AND d.status='approved' AND (d.locked_user_id IS NULL OR d.locked_user_id=u.id)
	AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at>?)`

func profileLanguageArgs(session DeviceSession, unlock string, now time.Time) ([]any, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return nil, ErrSessionDenied
	}
	return []any{digest, session.ID, session.UserID, timeArg(now), timeArg(now), timeArg(now)}, nil
}

func (s *Store) ProfileLanguage(ctx context.Context, session DeviceSession, unlock string, now time.Time) (string, error) {
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return "", err
	}
	var language string
	err = s.db.QueryRowContext(ctx, s.q("SELECT language FROM profiles WHERE id IN ("+ownProfileLanguageGuard+")"), args...).Scan(&language)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSessionDenied
	}
	return language, err
}

func (s *Store) SetProfileLanguage(ctx context.Context, session DeviceSession, unlock, language string, now time.Time) error {
	switch language {
	case "", "en", "fr", "de", "es", "it", "pt", "nl", "ja":
	default:
		return errors.New("invalid profile language")
	}
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, s.q("UPDATE profiles SET language=? WHERE id IN ("+ownProfileLanguageGuard+")"), append([]any{language}, args...)...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrSessionDenied
	}
	return err
}
