package store

import (
	"context"
	"strings"
	"testing"
)

func TestDevicePersistence(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		node := strings.Repeat("a", 64)
		d, err := s.RequestDevice(ctx, node, "Phone", "ios")
		if err != nil || d.ID == "" || d.Status != "pending" || d.NodeID != node {
			t.Fatalf("new device: %+v, %v", d, err)
		}
		got, err := s.RequestDevice(ctx, node, "Other name", "android")
		if err != nil || got != d {
			t.Fatalf("repeat registration: %+v, %v", got, err)
		}
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE devices SET status = ? WHERE id = ?`), "revoked", d.ID); err != nil {
			t.Fatal(err)
		}
		got, err = s.RequestDevice(ctx, node, "Phone", "ios")
		if err != nil || got.ID != d.ID || got.Status != "revoked" {
			t.Fatalf("revoked device registration: %+v, %v", got, err)
		}
		for _, invalid := range []string{"short", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
			if _, err := s.RequestDevice(ctx, invalid, "Phone", "ios"); err == nil {
				t.Fatal("invalid node ID accepted")
			}
		}
	})
}
