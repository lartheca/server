package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Device contains transport identity and approval metadata.
type Device struct {
	ID, NodeID, Name, Platform, Status string
}

// RequestDevice records an authenticated transport identity as pending.
// A repeated request never changes an existing device or its approval state.
// The caller must take nodeID from the trusted gateway, not the request body.
func (s *Store) RequestDevice(ctx context.Context, nodeID, name, platform string) (Device, error) {
	return s.RequestDeviceWithHint(ctx, nodeID, name, platform, "", false)
}

// RequestDeviceWithHint stores an untrusted account hint without exposing account existence.
func (s *Store) RequestDeviceWithHint(ctx context.Context, nodeID, name, platform, email string, shared bool) (Device, error) {
	if len(nodeID) != 64 || strings.IndexFunc(nodeID, func(r rune) bool {
		return !strings.ContainsRune("0123456789abcdef", r)
	}) >= 0 || strings.TrimSpace(name) == "" || strings.TrimSpace(platform) == "" {
		return Device{}, errors.New("store: invalid device")
	}
	_, err := s.db.ExecContext(ctx, s.q(`INSERT INTO devices(id, node_id, name, platform, requested_user_id, shared) VALUES (?, ?, ?, ?, (SELECT id FROM users WHERE lower(username) = lower(?)), ?) ON CONFLICT(node_id) DO NOTHING`), NewID(), nodeID, name, platform, strings.TrimSpace(email), shared)
	if err != nil {
		return Device{}, err
	}
	return s.DeviceByNodeID(ctx, nodeID)
}

// DeviceByNodeID resolves a transport identity without authorizing it.
func (s *Store) DeviceByNodeID(ctx context.Context, nodeID string) (Device, error) {
	var d Device
	err := s.db.QueryRowContext(ctx, s.q(`SELECT id, node_id, name, platform, status FROM devices WHERE node_id = ?`), nodeID).Scan(&d.ID, &d.NodeID, &d.Name, &d.Platform, &d.Status)
	return d, err
}

// ErrDeviceDenied covers nonexistent devices and unauthorized transitions.
var ErrDeviceDenied = errors.New("store: device operation denied")

// ApproveDevice is an internal primitive called only after the caller has
// authenticated an unlocked main profile. Delegated approvers may approve
// only requests addressed to them, and the resulting device is locked to them.
func (s *Store) ApproveDevice(ctx context.Context, deviceID, actorID string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, s.q(`
		UPDATE devices SET status = 'approved', approved_by = ?, approved_at = ?,
		  locked_user_id = CASE WHEN EXISTS (SELECT 1 FROM users WHERE id = ? AND is_admin = ?) THEN NULL ELSE ? END
		WHERE id = ? AND status = 'pending'
		  AND EXISTS (SELECT 1 FROM users u WHERE u.id = ?
		    AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
		    AND (u.is_admin = ? OR (u.can_approve_devices = ? AND devices.requested_user_id = u.id)))
	`), actorID, timeArg(now), actorID, true, actorID, deviceID, actorID, timeArg(now), true, true)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrDeviceDenied
	}
	return nil
}

// RevokeDevice permanently revokes an approved or pending device, its sessions
// and profile unlocks atomically. Caller must authenticate an unlocked main
// profile. Delegated approvers may revoke only devices locked to their account.
func (s *Store) RevokeDevice(ctx context.Context, deviceID, actorID string, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.q(`
			UPDATE devices SET status = 'revoked'
			WHERE id = ? AND status IN ('pending', 'approved')
			  AND EXISTS (SELECT 1 FROM users u WHERE u.id = ?
			    AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
			    AND (u.is_admin = ? OR (u.can_approve_devices = ? AND devices.locked_user_id = u.id)))
		`), deviceID, actorID, timeArg(now), true, true)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDeviceDenied
		}
		if _, err := tx.ExecContext(ctx, s.q(`UPDATE device_sessions SET revoked_at = ? WHERE device_id = ? AND revoked_at IS NULL`), timeArg(now), deviceID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.q(`DELETE FROM profile_unlocks WHERE session_id IN (SELECT id FROM device_sessions WHERE device_id = ?)`), deviceID)
		return err
	})
}
