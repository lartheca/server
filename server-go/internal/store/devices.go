package store

import (
	"context"
	"errors"
	"strings"
)

// Device contains transport identity and approval metadata.
type Device struct {
	ID, NodeID, Name, Platform, Status string
}

// RequestDevice records an authenticated transport identity as pending.
// A repeated request never changes an existing device or its approval state.
// The caller must take nodeID from the trusted gateway, not the request body.
func (s *Store) RequestDevice(ctx context.Context, nodeID, name, platform string) (Device, error) {
	if len(nodeID) != 64 || strings.IndexFunc(nodeID, func(r rune) bool {
		return !strings.ContainsRune("0123456789abcdef", r)
	}) >= 0 || strings.TrimSpace(name) == "" || strings.TrimSpace(platform) == "" {
		return Device{}, errors.New("store: invalid device")
	}
	_, err := s.db.ExecContext(ctx, s.q(`INSERT INTO devices(id, node_id, name, platform) VALUES (?, ?, ?, ?) ON CONFLICT(node_id) DO NOTHING`), NewID(), nodeID, name, platform)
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
