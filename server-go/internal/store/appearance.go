package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrAppearanceDenied = errors.New("store: appearance publication denied")
var ErrAppearanceConflict = errors.New("store: appearance revision conflict")

func (s *Store) Appearance(ctx context.Context) (string, error) {
	var document string
	err := s.db.QueryRowContext(ctx, "SELECT document FROM server_appearance WHERE id = 1").Scan(&document)
	return document, err
}

// PublishAppearance performs authorization and optimistic concurrency checks in
// the same statement as the update. Delegated device approvers cannot publish.
func (s *Store) PublishAppearance(ctx context.Context, session DeviceSession, unlock string, revision int64, document string, now time.Time) error {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrAppearanceDenied
	}
	var next int64
	err = s.db.QueryRowContext(ctx, s.q(`
		UPDATE server_appearance SET revision = revision + 1, document = ?
		WHERE id = 1 AND revision = ?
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
		RETURNING revision
	`), document, revision, digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), true, timeArg(now)).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		// Avoid disclosing whether a stale revision exists to unauthorized users.
		if err := s.ResolveMainUnlock(ctx, session, unlock, now); err != nil {
			return ErrAppearanceDenied
		}
		var admin bool
		err := s.db.QueryRowContext(ctx, s.q("SELECT is_admin FROM users WHERE id = ?"), session.UserID).Scan(&admin)
		if err != nil {
			return err
		}
		if !admin {
			return ErrAppearanceDenied
		}
		return ErrAppearanceConflict
	}
	return err
}
