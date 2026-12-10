package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBootstrap(t *testing.T) {
	forEachDB(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now().UTC()
		old, err := s.BootstrapToken(ctx, now)
		if err != nil || old == "" {
			t.Fatal("initial token unavailable", err)
		}
		token, err := s.BootstrapToken(ctx, now)
		if err != nil || token == "" || token == old {
			t.Fatal("token rotation failed", err)
		}
		in := BootstrapInput{Token: old, NodeID: strings.Repeat("a", 64), Email: "owner@example.test", PasswordHash: "hash", ProfileName: "Owner", PINHash: "pin", DeviceName: "Phone", Platform: "ios"}
		if err := s.CompleteBootstrap(ctx, in, now); !errors.Is(err, ErrBootstrapDenied) {
			t.Fatal("rotated token accepted", err)
		}
		in.Token = token
		bad := in
		bad.NodeID = "invalid"
		if err := s.CompleteBootstrap(ctx, bad, now); err == nil {
			t.Fatal("invalid device accepted")
		}
		// The failed transaction must leave the token usable.
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for i := range 2 {
			candidate := in
			if i == 1 {
				candidate.Email = "second@example.test"
				candidate.NodeID = strings.Repeat("b", 64)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- s.CompleteBootstrap(ctx, candidate, now)
			}()
		}
		wg.Wait()
		close(results)
		successes := 0
		for err := range results {
			if err == nil {
				successes++
			} else if !errors.Is(err, ErrBootstrapDenied) {
				t.Fatal(err)
			}
		}
		if successes != 1 {
			t.Fatalf("successful bootstrap count: %d", successes)
		}
		for _, query := range []string{"SELECT count(*) FROM users", "SELECT count(*) FROM profiles", "SELECT count(*) FROM devices WHERE status = 'approved'"} {
			var n int
			if err := s.db.QueryRowContext(ctx, query).Scan(&n); err != nil || n != 1 {
				t.Fatalf("bootstrap row count: %d, %v", n, err)
			}
		}
		if err := s.CompleteBootstrap(ctx, in, now); !errors.Is(err, ErrBootstrapDenied) {
			t.Fatal("bootstrap replay accepted", err)
		}
		if token, err := s.BootstrapToken(ctx, now); err != nil || token != "" {
			t.Fatal("new bootstrap token issued after setup", err)
		}
	})
}
