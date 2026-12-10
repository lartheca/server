package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrAppearanceAssetLimit = errors.New("store: appearance asset limit reached")

// SaveAppearanceAsset serializes uploads using the singleton appearance row.
// A fixed asset count bounds the database footprint even for abandoned drafts.
func (s *Store) SaveAppearanceAsset(ctx context.Context, session DeviceSession, unlock, id, mediaType string, data []byte, now time.Time) error {
	digest, err := OpaqueTokenDigest(unlock)
	if err != nil {
		return ErrAppearanceDenied
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.q(`
			UPDATE server_appearance SET revision = revision WHERE id = 1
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
		`), digest, session.ID, session.UserID, timeArg(now), true, timeArg(now), true, timeArg(now))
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
		var exists int
		if err := tx.QueryRowContext(ctx, s.q("SELECT count(*) FROM appearance_assets WHERE id = ?"), id).Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			return nil
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM appearance_assets").Scan(&count); err != nil {
			return err
		}
		if count >= 64 {
			return ErrAppearanceAssetLimit
		}
		_, err = tx.ExecContext(ctx, s.q("INSERT INTO appearance_assets(id, media_type, data) VALUES (?, ?, ?)"), id, mediaType, data)
		return err
	})
}

func (s *Store) AppearanceAsset(ctx context.Context, id string) (string, []byte, error) {
	var mediaType string
	var data []byte
	err := s.db.QueryRowContext(ctx, s.q("SELECT media_type, data FROM appearance_assets WHERE id = ?"), id).Scan(&mediaType, &data)
	return mediaType, data, err
}
