package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const privateUnlockLifetime = 10 * time.Minute

// A private reauthentication is tied to the exact ordinary profile unlock,
// device session, account grant and profile grant. Never use this guard for
// ordinary catalogue access.
const privateUnlockProfileGuard = ownProfileLanguageGuard + `
	AND p.max_age IS NULL AND p.pin_hash IS NOT NULL
	AND EXISTS (SELECT 1 FROM private_profile_grants g
		JOIN private_account_grants a ON a.user_id=g.user_id
		WHERE g.profile_id=p.id AND g.user_id=p.user_id)`

func (s *Store) PrivatePINHash(ctx context.Context, session DeviceSession, unlock string, now time.Time) (string, error) {
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return "", err
	}
	var hash string
	err = s.db.QueryRowContext(ctx, s.q("SELECT pin_hash FROM profiles WHERE id IN ("+privateUnlockProfileGuard+")"), args...).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && hash == "") {
		return "", ErrSessionDenied
	}
	return hash, err
}

// IssuePrivateUnlock requires prior verification of the currently stored PIN.
func (s *Store) IssuePrivateUnlock(ctx context.Context, session DeviceSession, unlock, verifiedHash string, now time.Time) (string, time.Time, error) {
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil || verifiedHash == "" {
		return "", time.Time{}, ErrSessionDenied
	}
	expires := now.Add(privateUnlockLifetime).UTC().Truncate(time.Millisecond)
	if session.ExpiresAt.Before(expires) {
		expires = session.ExpiresAt
	}
	if !expires.After(now) {
		return "", time.Time{}, ErrSessionDenied
	}
	token, digest := NewOpaqueToken()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Remove expired tokens and replace any previous private unlock on
		// this ordinary unlock, without touching other devices.
		if _, err := tx.ExecContext(ctx, s.q("DELETE FROM private_unlocks WHERE expires_at<=? OR profile_unlock_id IN (SELECT id FROM profile_unlocks WHERE token_hash=? AND session_id=? AND user_id=?)"), timeArg(now), args[0], session.ID, session.UserID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, s.q(`INSERT INTO private_unlocks(token_hash,profile_unlock_id,profile_id,expires_at)
			SELECT ?,k.id,k.profile_id,? FROM profile_unlocks k JOIN profiles p ON p.id=k.profile_id
			WHERE k.token_hash=? AND k.session_id=? AND k.user_id=? AND p.pin_hash=?
			AND p.id IN (`+privateUnlockProfileGuard+`)`), append([]any{digest, timeArg(expires), args[0], session.ID, session.UserID, verifiedHash}, args...)...)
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
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

func (s *Store) ResolvePrivateUnlock(ctx context.Context, session DeviceSession, unlock, token string, now time.Time) error {
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return err
	}
	digest, err := OpaqueTokenDigest(token)
	if err != nil {
		return ErrSessionDenied
	}
	var found string
	err = s.db.QueryRowContext(ctx, s.q(`SELECT t.profile_id FROM private_unlocks t
		JOIN profile_unlocks k ON k.id=t.profile_unlock_id AND k.profile_id=t.profile_id
		WHERE t.token_hash=? AND t.expires_at>? AND k.token_hash=?
		AND k.session_id=? AND k.user_id=? AND t.profile_id IN (`+privateUnlockProfileGuard+`)`),
		append([]any{digest, timeArg(now), args[0], session.ID, session.UserID}, args...)...).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSessionDenied
	}
	return err
}

func (s *Store) RevokePrivateUnlock(ctx context.Context, session DeviceSession, unlock, token string) error {
	parent, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrSessionDenied
	}
	digest, err := OpaqueTokenDigest(token)
	if err != nil {
		return ErrSessionDenied
	}
	_, err = s.db.ExecContext(ctx, s.q(`DELETE FROM private_unlocks WHERE token_hash=?
		AND profile_unlock_id IN (SELECT id FROM profile_unlocks WHERE token_hash=? AND session_id=? AND user_id=?)`),
		digest, parent, session.ID, session.UserID)
	return err
}
