package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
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

// LoginCredential returns the hash only to the authentication layer, for an
// eligible account and approved device. Never serialize or log the result.
func (s *Store) LoginCredential(ctx context.Context, nodeID, email string, now time.Time) (string, string, error) {
	var userID, hash string
	err := s.db.QueryRowContext(ctx, s.q(`
		SELECT u.id, u.password_hash FROM users u JOIN devices d ON d.node_id = ?
		WHERE lower(u.username) = lower(?) AND d.status = 'approved'
		  AND (d.locked_user_id IS NULL OR d.locked_user_id = u.id)
		  AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
	`), nodeID, strings.TrimSpace(email), timeArg(now)).Scan(&userID, &hash)
	return userID, hash, err
}
