// Package vault protects provider credentials at rest using AES-256-GCM.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type Vault struct {
	aead cipher.AEAD
}

// Open creates a private key once, or loads the existing key. It never
// replaces a malformed key. Back up the key separately from the database.
func Open(dir string) (*Vault, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "provider-vault.key")
	key, err := readKey(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		// Publish only a complete, synced key; link cannot overwrite.
		var f *os.File
		f, err = os.CreateTemp(dir, ".vault-key-")
		if err != nil {
			return nil, err
		}
		defer os.Remove(f.Name())
		_, writeErr := f.Write(key)
		syncErr := f.Sync()
		closeErr := f.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			return nil, err
		}
		if err := os.Link(f.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		var d *os.File
		d, err = os.Open(dir)
		if err != nil {
			return nil, err
		}
		err = errors.Join(d.Sync(), d.Close())
		if err != nil {
			return nil, err
		}
		clear(key)
		key, err = readKey(path)
	}
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return New(key)
}

func readKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 32 {
		return nil, errors.New("vault: invalid key file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("vault: cannot read key")
	}
	return key, nil
}

func New(key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, errors.New("vault: invalid key size")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
}

// Seal binds a credential to its provider identity and format version.
func (v *Vault) Seal(provider string, plaintext []byte) ([]byte, []byte, error) {
	if provider == "" || len(plaintext) == 0 || len(plaintext) > 4096 {
		return nil, nil, errors.New("vault: invalid credential")
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, v.aead.Seal(nil, nonce, plaintext, []byte("lartheca/vault/v1:"+provider)), nil
}

func (v *Vault) Unseal(provider string, nonce, ciphertext []byte) ([]byte, error) {
	if provider == "" || len(nonce) != v.aead.NonceSize() || len(ciphertext) > 4096+v.aead.Overhead() {
		return nil, errors.New("vault: invalid encrypted credential")
	}
	out, err := v.aead.Open(nil, nonce, ciphertext, []byte("lartheca/vault/v1:"+provider))
	if err != nil {
		return nil, errors.New("vault: credential authentication failed")
	}
	return out, nil
}
