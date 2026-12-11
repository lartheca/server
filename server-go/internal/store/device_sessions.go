package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrSessionDenied deliberately does not distinguish invalid credentials,
// unknown devices, expired accounts or revoked sessions.
var ErrSessionDenied = errors.New("store: session denied")

// DeviceSession contains session metadata, not the bearer token or its digest.
type DeviceSession struct {
	ID, DeviceID, UserID string
	ExpiresAt            time.Time
}

// IssueDeviceSession is called only after credential verification. It checks
// device approval, account binding and account eligibility again at insertion.
func (s *Store) IssueDeviceSession(ctx context.Context, nodeID, userID string, now, expires time.Time) (DeviceSession, string, error) {
	now = now.UTC().Truncate(time.Millisecond)
	expires = expires.UTC().Truncate(time.Millisecond)
	if !expires.After(now) {
		return DeviceSession{}, "", ErrSessionDenied
	}
	token, digest := NewOpaqueToken()
	session := DeviceSession{ID: NewID(), UserID: userID, ExpiresAt: expires}
	err := s.db.QueryRowContext(ctx, s.q(`
		INSERT INTO device_sessions(id, device_id, user_id, token_hash, expires_at, created_at)
		SELECT ?, d.id, u.id, ?, ?, ?
		FROM devices d JOIN users u ON u.id = ?
		WHERE d.node_id = ? AND d.status = 'approved'
		  AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		  AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
		RETURNING device_id
	`), session.ID, digest, timeArg(expires), timeArg(now), userID, nodeID, timeArg(now)).Scan(&session.DeviceID)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceSession{}, "", ErrSessionDenied
	}
	if err != nil {
		return DeviceSession{}, "", err
	}
	return session, token, nil
}

// ResolveDeviceSession checks the authenticated NodeID on every request,
// together with session, device and account eligibility.
func (s *Store) ResolveDeviceSession(ctx context.Context, nodeID, token string, now time.Time) (DeviceSession, error) {
	digest, err := OpaqueTokenDigest(token)
	if err != nil {
		return DeviceSession{}, ErrSessionDenied
	}
	var session DeviceSession
	err = s.db.QueryRowContext(ctx, s.q(`
		SELECT x.id, x.device_id, x.user_id, x.expires_at
		FROM device_sessions x JOIN devices d ON d.id = x.device_id
		JOIN users u ON u.id = x.user_id
		WHERE x.token_hash = ? AND d.node_id = ?
		  AND x.revoked_at IS NULL AND x.expires_at > ?
		  AND d.status = 'approved'
		  AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		  AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
	`), digest, nodeID, timeArg(now), timeArg(now)).Scan(&session.ID, &session.DeviceID, &session.UserID, dbTime{&session.ExpiresAt})
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceSession{}, ErrSessionDenied
	}
	if err != nil {
		return DeviceSession{}, err
	}
	return session, nil
}

// RevokeDeviceSession is an idempotent logout scoped to the authenticated
// device and presented token. Unknown or already revoked tokens are no-ops.
func (s *Store) RevokeDeviceSession(ctx context.Context, nodeID, token string, now time.Time) error {
	digest, err := OpaqueTokenDigest(token)
	if err != nil {
		return nil
	}
	_, err = s.db.ExecContext(ctx, s.q(`
		UPDATE device_sessions SET revoked_at = ?
		WHERE token_hash = ? AND revoked_at IS NULL
		  AND device_id IN (SELECT id FROM devices WHERE node_id = ?)
	`), timeArg(now), digest, nodeID)
	return err
}

// RecordDeviceActivity coalesces authenticated activity writes to one per minute.
// This is an observation timestamp, not a live connection or heartbeat.
func (s *Store) RecordDeviceActivity(ctx context.Context, session DeviceSession, now time.Time) error {
	_, err := s.db.ExecContext(ctx, s.q(`
		UPDATE devices SET last_seen_at = ?
		WHERE id = ? AND status = 'approved'
		AND (last_seen_at IS NULL OR last_seen_at < ?)
		AND EXISTS (SELECT 1 FROM device_sessions x JOIN users u ON u.id = x.user_id
		 WHERE x.id = ? AND x.device_id = devices.id AND x.user_id = ?
		 AND x.revoked_at IS NULL AND x.expires_at > ?
		 AND (devices.locked_user_id IS NULL OR devices.locked_user_id = u.id)
		 AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?))
	`), timeArg(now), session.DeviceID, timeArg(now.Add(-time.Minute)), session.ID, session.UserID, timeArg(now), timeArg(now))
	return err
}
