package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Account contains identity metadata, never credential hashes.
type Account struct {
	ID, Email, DisplayName     string
	IsAdmin, CanApproveDevices bool
}

// CreateAccount creates an account and its main profile in one transaction.
// Credential hashes must already be produced by the authentication layer.
// This is an internal persistence primitive, not an authorization decision.
func (s *Store) CreateAccount(ctx context.Context, email, displayName, passwordHash, profileName, pinHash string, admin bool) (Account, string, error) {
	email = strings.TrimSpace(email)
	if email == "" || strings.TrimSpace(displayName) == "" || passwordHash == "" || strings.TrimSpace(profileName) == "" || (admin && pinHash == "") {
		return Account{}, "", errors.New("store: invalid account or main profile")
	}
	account := Account{ID: NewID(), Email: email, DisplayName: displayName, IsAdmin: admin, CanApproveDevices: admin}
	profileID := NewID()
	var pin any
	if pinHash != "" {
		pin = pinHash
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO users(id, username, display_name, password_hash, is_admin, can_approve_devices) VALUES (?, ?, ?, ?, ?, ?)`), account.ID, account.Email, account.DisplayName, passwordHash, admin, admin); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.q(`INSERT INTO profiles(id, user_id, name, is_main, pin_hash) VALUES (?, ?, ?, ?, ?)`), profileID, account.ID, profileName, true, pin)
		return err
	})
	if err != nil {
		return Account{}, "", err
	}
	return account, profileID, nil
}

// AccountByEmail resolves an account without exposing credentials.
func (s *Store) AccountByEmail(ctx context.Context, email string) (Account, error) {
	var a Account
	err := s.db.QueryRowContext(ctx, s.q(`SELECT id, username, display_name, is_admin, can_approve_devices FROM users WHERE lower(username) = lower(?)`), strings.TrimSpace(email)).Scan(&a.ID, &a.Email, &a.DisplayName, &a.IsAdmin, &a.CanApproveDevices)
	return a, err
}
