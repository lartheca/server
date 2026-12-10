package auth

import (
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := NewLimiter()
	now := time.Now()
	a := l.Acquire("a", now)
	b := l.Acquire("b", now)
	if a == nil || b == nil {
		t.Fatal("initial work rejected")
	}
	if l.Acquire("c", now) != nil {
		t.Fatal("global limit exceeded")
	}
	a()
	if l.Acquire("a", now) != nil {
		t.Fatal("peer cooldown ignored")
	}
	c := l.Acquire("c", now)
	if c == nil {
		t.Fatal("released capacity unavailable")
	}
	c()
	b()
	a = l.Acquire("a", now.Add(time.Second))
	if a == nil {
		t.Fatal("cooldown did not expire")
	}
	a()
}
