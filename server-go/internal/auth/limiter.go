package auth

import (
	"sync"
	"time"
)

// Limiter bounds expensive authentication operations globally and per peer.
// It is process-local; persistent account-level controls remain necessary.
type Limiter struct {
	mu     sync.Mutex
	peers  map[string]time.Time
	active chan struct{}
}

func NewLimiter() *Limiter {
	return &Limiter{peers: make(map[string]time.Time), active: make(chan struct{}, 2)}
}

// Acquire returns a release function or nil when the request must be refused.
// A single peer may begin one operation per second. The map is bounded.
func (l *Limiter) Acquire(peer string, now time.Time) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if until, ok := l.peers[peer]; ok && now.Before(until) {
		return nil
	}
	if len(l.peers) >= 4096 {
		for id, until := range l.peers {
			if !now.Before(until) {
				delete(l.peers, id)
			}
		}
		if len(l.peers) >= 4096 {
			return nil
		}
	}
	select {
	case l.active <- struct{}{}:
		l.peers[peer] = now.Add(time.Second)
		return func() { <-l.active }
	default:
		return nil
	}
}
