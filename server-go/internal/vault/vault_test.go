package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestVaultPersistence(t *testing.T) {
	dir := t.TempDir()
	v, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("example-credential")
	nonce, encrypted, err := v.Seal("tmdb", secret)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, secret) {
		t.Fatal("plaintext found in ciphertext")
	}
	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := second.Unseal("tmdb", nonce, encrypted)
	if err != nil || !bytes.Equal(plain, secret) {
		t.Fatal("credential did not survive restart")
	}
	if _, err := second.Unseal("radarr", nonce, encrypted); err == nil {
		t.Fatal("credential accepted for a different provider")
	}
	otherNonce, _, err := second.Seal("tmdb", secret)
	if err != nil || bytes.Equal(nonce, otherNonce) {
		t.Fatal("nonce reuse")
	}
	encrypted[0] ^= 1
	if _, err := second.Unseal("tmdb", nonce, encrypted); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
}

func TestInvalidKeyIsNotReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provider-vault.key")
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("invalid key accepted")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "invalid" {
		t.Fatal("existing key replaced")
	}
}
