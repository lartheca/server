package store

import (
	"strings"
	"testing"
)

func TestOpaqueTokens(t *testing.T) {
	seen := make(map[string]bool)
	for range 128 {
		token, digest := NewOpaqueToken()
		if len(token) != 43 || len(digest) != 64 || seen[token] {
			t.Fatal("invalid or duplicate generated token")
		}
		seen[token] = true
		got, err := OpaqueTokenDigest(token)
		if err != nil || got != digest {
			t.Fatal("token digest did not round trip")
		}
	}
	for _, invalid := range []string{"", strings.Repeat("a", 42), strings.Repeat("a", 43), strings.Repeat("+", 43), strings.Repeat("A", 43) + "="} {
		if digest, err := OpaqueTokenDigest(invalid); err == nil || digest != "" {
			t.Fatal("invalid token accepted")
		}
	}
}
