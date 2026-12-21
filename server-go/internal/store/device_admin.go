package store

import (
	"context"
	"time"
)

type ManagedDevice struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Platform        string     `json:"platform"`
	Status          string     `json:"status"`
	Shared          bool       `json:"shared"`
	LockedAccountID *string    `json:"locked_account_id"`
	ValidSessions   int        `json:"valid_sessions"`
	LastSeenAt      *time.Time `json:"last_seen_at"`
}

func (s *Store) ListManagedDevices(ctx context.Context, actorID string, now time.Time) ([]ManagedDevice, error) {
	var allowed bool
	err := s.db.QueryRowContext(ctx, s.q(`SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > ?) AND (is_admin = ? OR can_approve_devices = ?))`), actorID, timeArg(now), true, true).Scan(&allowed)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrDeviceDenied
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT d.id, d.name, d.platform, d.status, d.shared, d.locked_user_id,
		COALESCE(d.last_seen_at, ?), d.last_seen_at IS NOT NULL,
		(SELECT count(*) FROM device_sessions x JOIN users a ON a.id = x.user_id
		 WHERE x.device_id = d.id AND d.status = 'approved' AND x.revoked_at IS NULL
		 AND x.expires_at > ? AND a.disabled_at IS NULL AND (a.expires_at IS NULL OR a.expires_at > ?)
		 AND (d.locked_user_id IS NULL OR d.locked_user_id = a.id)
		 AND (u.is_admin = true OR a.id = u.id))
		FROM devices d JOIN users u ON u.id = ?
		WHERE u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
		  AND (u.is_admin = ? OR (u.can_approve_devices = ? AND
		    ((d.status = 'pending' AND d.requested_user_id = u.id) OR d.locked_user_id = u.id)))
		ORDER BY d.created_at, d.id
	`), timeArg(now), timeArg(now), timeArg(now), actorID, timeArg(now), true, true)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ManagedDevice, 0)
	for rows.Next() {
		var d ManagedDevice
		var seen time.Time
		var hasSeen bool
		if err := rows.Scan(&d.ID, &d.Name, &d.Platform, &d.Status, &d.Shared, &d.LockedAccountID, dbTime{&seen}, &hasSeen, &d.ValidSessions); err != nil {
			return nil, err
		}
		if hasSeen {
			d.LastSeenAt = &seen
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
