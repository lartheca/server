package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// NewOpaqueToken returns a 256-bit random bearer token and its storage digest.
// Only the digest may be persisted. Neither value should be logged.
func NewOpaqueToken() (token, digest string) {
	var raw [32]byte
	rand.Read(raw[:])
	token = base64.RawURLEncoding.EncodeToString(raw[:])
	digest, _ = OpaqueTokenDigest(token)
	return token, digest
}

// OpaqueTokenDigest accepts only canonical, unpadded base64url tokens
// encoding exactly 32 bytes. Invalid input is never echoed in errors.
func OpaqueTokenDigest(token string) (string, error) {
	if len(token) != 43 {
		return "", errors.New("invalid opaque token")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != token {
		return "", errors.New("invalid opaque token")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
