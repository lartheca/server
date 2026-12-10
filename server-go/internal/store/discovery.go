package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// DiscoveryCredential is only used internally by the TMDB connector.
// Age-restricted profiles are denied until certification filtering exists.
func (s *Store) DiscoveryCredential(ctx context.Context, session DeviceSession, unlock string, now time.Time) ([]byte, []byte, error) {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return nil, nil, ErrSessionDenied
	}
	var nonce, encrypted []byte
	err = s.db.QueryRowContext(ctx, s.q(`
		SELECT z.nonce, z.ciphertext
		FROM profile_unlocks k
		JOIN profiles p ON p.id=k.profile_id AND p.user_id=k.user_id
		JOIN device_sessions x ON x.id=k.session_id AND x.user_id=k.user_id
		JOIN devices d ON d.id=x.device_id
		JOIN users u ON u.id=x.user_id
		LEFT JOIN secrets z ON z.provider='tmdb'
		WHERE k.token_hash=? AND k.session_id=? AND k.user_id=?
		AND k.expires_at>? AND p.max_age IS NULL
		AND x.revoked_at IS NULL AND x.expires_at>?
		AND d.status='approved' AND (d.locked_user_id IS NULL OR d.locked_user_id=u.id)
		AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at>?)
	`), digest, session.ID, session.UserID, timeArg(now), timeArg(now), timeArg(now)).Scan(&nonce, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrSessionDenied
	}
	return nonce, encrypted, err
}
