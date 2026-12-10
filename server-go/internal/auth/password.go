// Package auth provides authentication primitives, not authorization policy.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	memoryKiB      = 64 * 1024
	iterations     = 3
	parallelism    = 4
	saltBytes      = 16
	hashBytes      = 32
	maxSecretBytes = 1024
	phcPrefix      = "$argon2id$v=19$m=65536,t=3,p=4$"
)

var encoding = base64.RawStdEncoding.Strict()
var ErrInvalidSecret = errors.New("auth: invalid secret")

// HashSecret hashes a password or PIN with a fresh random salt.
// Length and PIN policy are enforced separately by callers.
func HashSecret(secret string) (string, error) {
	if len(secret) == 0 || len(secret) > maxSecretBytes {
		return "", ErrInvalidSecret
	}
	var salt [saltBytes]byte
	rand.Read(salt[:])
	hash := argon2.IDKey([]byte(secret), salt[:], iterations, memoryKiB, parallelism, hashBytes)
	return phcPrefix + encoding.EncodeToString(salt[:]) + "$" + encoding.EncodeToString(hash), nil
}

// VerifySecret accepts only the current fixed-cost PHC format. Unknown
// versions or costs fail closed before allocating Argon2 working memory.
// Future profiles must be explicitly allowlisted before migration.
func VerifySecret(secret, phc string) bool {
	if len(secret) == 0 || len(secret) > maxSecretBytes || len(phc) != len(phcPrefix)+22+1+43 {
		return false
	}
	body, ok := strings.CutPrefix(phc, phcPrefix)
	if !ok {
		return false
	}
	saltText, hashText, ok := strings.Cut(body, "$")
	if !ok {
		return false
	}
	salt, err := encoding.DecodeString(saltText)
	if err != nil || len(salt) != saltBytes || encoding.EncodeToString(salt) != saltText {
		return false
	}
	want, err := encoding.DecodeString(hashText)
	if err != nil || len(want) != hashBytes || encoding.EncodeToString(want) != hashText {
		return false
	}
	got := argon2.IDKey([]byte(secret), salt, iterations, memoryKiB, parallelism, hashBytes)
	return subtle.ConstantTimeCompare(got, want) == 1
}
