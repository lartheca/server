package store

import (
	"context"
	"database/sql"
	"time"
)

const providerAdminGuard = `EXISTS (
	SELECT 1 FROM profile_unlocks k
	JOIN profiles p ON p.id=k.profile_id AND p.user_id=k.user_id
	JOIN device_sessions x ON x.id=k.session_id AND x.user_id=k.user_id
	JOIN devices d ON d.id=x.device_id JOIN users u ON u.id=x.user_id
	WHERE k.token_hash=? AND k.session_id=? AND k.user_id=?
	AND k.expires_at>? AND p.is_main=? AND p.pin_hash IS NOT NULL
	AND x.revoked_at IS NULL AND x.expires_at>?
	AND d.status='approved' AND (d.locked_user_id IS NULL OR d.locked_user_id=u.id)
	AND u.is_admin=? AND u.disabled_at IS NULL
	AND (u.expires_at IS NULL OR u.expires_at>?)
)`

func providerAdminArgs(session DeviceSession, unlock string, now time.Time) ([]any, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return nil, ErrAppearanceDenied
	}
	return []any{digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), true, timeArg(now)}, nil
}

func (s *Store) ProviderCredentialStatus(ctx context.Context, session DeviceSession, unlock, provider string, now time.Time) (bool, error) {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return false, err
	}
	var configured bool
	err = s.db.QueryRowContext(ctx, s.q("SELECT EXISTS (SELECT 1 FROM secrets WHERE provider=?) WHERE "+providerAdminGuard), append([]any{provider}, args...)...).Scan(&configured)
	if err == sql.ErrNoRows {
		return false, ErrAppearanceDenied
	}
	return configured, err
}

func (s *Store) SaveProviderCredential(ctx context.Context, session DeviceSession, unlock, provider string, nonce, encrypted []byte, now time.Time) error {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, s.q("INSERT INTO secrets(provider,nonce,ciphertext,updated_at) SELECT ?,?,?,? WHERE "+providerAdminGuard+" ON CONFLICT(provider) DO UPDATE SET nonce=excluded.nonce,ciphertext=excluded.ciphertext,updated_at=excluded.updated_at"), append([]any{provider, nonce, encrypted, timeArg(now)}, args...)...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrAppearanceDenied
	}
	return err
}

func (s *Store) DeleteProviderCredential(ctx context.Context, session DeviceSession, unlock, provider string, now time.Time) error {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return err
	}
	_, err = s.ProviderCredentialStatus(ctx, session, unlock, provider, now)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.q("DELETE FROM secrets WHERE provider=? AND "+providerAdminGuard), append([]any{provider}, args...)...)
	return err
}

// ReadProviderCredential returns encrypted data only to the authorized server handler.
func (s *Store) ReadProviderCredential(ctx context.Context, session DeviceSession, unlock, provider string, now time.Time) ([]byte, []byte, error) {
	args, err := providerAdminArgs(session, unlock, now)
	if err != nil {
		return nil, nil, err
	}
	var nonce, encrypted []byte
	err = s.db.QueryRowContext(ctx, s.q("SELECT nonce,ciphertext FROM secrets WHERE provider=? AND "+providerAdminGuard), append([]any{provider}, args...)...).Scan(&nonce, &encrypted)
	return nonce, encrypted, err
}
