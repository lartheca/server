package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrBootstrapDenied = errors.New("store: bootstrap denied")

// BootstrapToken rotates the one-time setup token on startup, unless an
// administrator exists. The migration row serializes setup and rotation.
func (s *Store) BootstrapToken(ctx context.Context, now time.Time) (string, error) {
	token, digest := NewOpaqueToken()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.lockBootstrap(ctx, tx); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, s.q(`SELECT count(*) FROM users WHERE is_admin = ?`), true).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			token = ""
			return nil
		}
		if _, err := tx.ExecContext(ctx, s.q(`UPDATE tickets SET revoked_at = ? WHERE purpose = 'bootstrap' AND revoked_at IS NULL`), timeArg(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.q(`INSERT INTO tickets(id, token_hash, purpose, expires_at) VALUES (?, ?, 'bootstrap', ?)`), NewID(), digest, timeArg(now.Add(24*time.Hour)))
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// lockBootstrap takes a write lock on a stable existing row in both dialects.
func (s *Store) lockBootstrap(ctx context.Context, tx *sql.Tx) error {
	r, err := tx.ExecContext(ctx, `UPDATE schema_migrations SET applied_at = applied_at WHERE version = '0002_access'`)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("store: bootstrap migration missing")
	}
	return nil
}

type BootstrapInput struct {
	Token, NodeID, Email, PasswordHash, ProfileName, PINHash, DeviceName, Platform string
	Shared                                                                         bool
}

// CompleteBootstrap consumes the ticket and creates the first admin, main
// profile and approved device in a single transaction.
func (s *Store) CompleteBootstrap(ctx context.Context, in BootstrapInput, now time.Time) error {
	digest, err := OpaqueTokenDigest(in.Token)
	if err != nil || in.PasswordHash == "" || in.PINHash == "" {
		return ErrBootstrapDenied
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.lockBootstrap(ctx, tx); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, s.q(`SELECT count(*) FROM users WHERE is_admin = ?`), true).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return ErrBootstrapDenied
		}
		r, err := tx.ExecContext(ctx, s.q(`UPDATE tickets SET use_count = use_count + 1, used_at = ? WHERE token_hash = ? AND purpose = 'bootstrap' AND revoked_at IS NULL AND expires_at > ? AND use_count < max_uses`), timeArg(now), digest, timeArg(now))
		if err != nil {
			return err
		}
		changed, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrBootstrapDenied
		}
		userID := NewID()
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO users(id, username, display_name, password_hash, is_admin, can_approve_devices) VALUES (?, ?, ?, ?, ?, ?)`), userID, in.Email, in.ProfileName, in.PasswordHash, true, true); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO profiles(id, user_id, name, is_main, pin_hash) VALUES (?, ?, ?, ?, ?)`), NewID(), userID, in.ProfileName, true, in.PINHash); err != nil {
			return err
		}
		r, err = tx.ExecContext(ctx, s.q(`INSERT INTO devices(id, node_id, name, platform, status, shared, approved_by, approved_at) VALUES (?, ?, ?, ?, 'approved', ?, ?, ?) ON CONFLICT(node_id) DO UPDATE SET status = 'approved', shared = excluded.shared, approved_by = excluded.approved_by, approved_at = excluded.approved_at WHERE devices.status = 'pending'`), NewID(), in.NodeID, in.DeviceName, in.Platform, in.Shared, userID, timeArg(now))
		if err != nil {
			return err
		}
		changed, err = r.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrBootstrapDenied
		}
		return nil
	})
}
