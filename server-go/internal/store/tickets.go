package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrTicketDenied = errors.New("store: ticket denied")

// IssueTicket requires a previously authenticated administrator main profile.
// The administrator and optional target account are checked in the insert.
func (s *Store) IssueTicket(ctx context.Context, actor, purpose, target string, uses int, now, expires time.Time) (string, error) {
	if (purpose != "device" && purpose != "invite") || uses < 1 || uses > 100 || !expires.After(now) ||
		(purpose == "device" && uses != 1) || (purpose == "invite" && target != "") {
		return "", ErrTicketDenied
	}
	token, digest := NewOpaqueToken()
	r, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO tickets(id, token_hash, purpose, created_by, target_user_id, max_uses, expires_at)
		SELECT ?, ?, ?, u.id, NULLIF(?, ''), ?, ?
		FROM users u WHERE u.id = ? AND u.is_admin = ?
		  AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)
		  AND (? = '' OR EXISTS (SELECT 1 FROM users target WHERE target.id = ?
		    AND target.disabled_at IS NULL AND (target.expires_at IS NULL OR target.expires_at > ?)))
	`), NewID(), digest, purpose, target, uses, timeArg(expires), actor, true, timeArg(now), target, target, timeArg(now))
	if err != nil {
		return "", err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", ErrTicketDenied
	}
	return token, nil
}

// CancelTicket invalidates a token whose delivery failed.
func (s *Store) CancelTicket(ctx context.Context, token string, now time.Time) error {
	digest, err := OpaqueTokenDigest(token)
	if err != nil {
		return ErrTicketDenied
	}
	_, err = s.db.ExecContext(ctx, s.q(`UPDATE tickets SET revoked_at = ? WHERE token_hash = ? AND purpose IN ('device', 'invite') AND revoked_at IS NULL`), timeArg(now), digest)
	return err
}

type TicketRedemption struct {
	Token, NodeID, DeviceName, Platform       string
	Shared                                    bool
	Email, PasswordHash, ProfileName, PINHash string
}

// RedeemTicket consumes one use and approves a new or pending device in the
// same transaction. Invitations create an ordinary account locked to its device.
func (s *Store) RedeemTicket(ctx context.Context, purpose string, in TicketRedemption, now time.Time) error {
	digest, err := OpaqueTokenDigest(in.Token)
	if err != nil || (purpose != "device" && purpose != "invite") {
		return ErrTicketDenied
	}
	if purpose == "invite" && (in.Email == "" || in.PasswordHash == "" || in.ProfileName == "") {
		return ErrTicketDenied
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var actor string
		var target sql.NullString
		err := tx.QueryRowContext(ctx, s.q(`
			UPDATE tickets SET use_count = use_count + 1, used_at = ?
			WHERE token_hash = ? AND purpose = ? AND revoked_at IS NULL
			  AND expires_at > ? AND use_count < max_uses
			  AND EXISTS (SELECT 1 FROM users u WHERE u.id = tickets.created_by
			    AND u.is_admin = ? AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?))
			  AND (target_user_id IS NULL OR EXISTS (SELECT 1 FROM users u WHERE u.id = tickets.target_user_id
			    AND u.disabled_at IS NULL AND (u.expires_at IS NULL OR u.expires_at > ?)))
			RETURNING created_by, target_user_id
		`), timeArg(now), digest, purpose, timeArg(now), true, timeArg(now), timeArg(now)).Scan(&actor, &target)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTicketDenied
		}
		if err != nil {
			return err
		}
		if purpose == "invite" {
			userID := NewID()
			r, err := tx.ExecContext(ctx, s.q(`INSERT INTO users(id, username, display_name, password_hash) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`), userID, in.Email, in.ProfileName, in.PasswordHash)
			if err != nil {
				return err
			}
			n, err := r.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrTicketDenied
			}
			var pin any
			if in.PINHash != "" {
				pin = in.PINHash
			}
			if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO profiles(id, user_id, name, is_main, pin_hash) VALUES (?, ?, ?, ?, ?)`), NewID(), userID, in.ProfileName, true, pin); err != nil {
				return err
			}
			target = sql.NullString{String: userID, Valid: true}
		}
		r, err := tx.ExecContext(ctx, s.q(`
			INSERT INTO devices(id, node_id, name, platform, status, shared, approved_by, approved_at, locked_user_id)
			VALUES (?, ?, ?, ?, 'approved', ?, ?, ?, ?)
			ON CONFLICT(node_id) DO UPDATE SET status = 'approved', shared = excluded.shared,
			  approved_by = excluded.approved_by, approved_at = excluded.approved_at, locked_user_id = excluded.locked_user_id
			WHERE devices.status = 'pending'
		`), NewID(), in.NodeID, in.DeviceName, in.Platform, in.Shared, actor, timeArg(now), target)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrTicketDenied
		}
		return nil
	})
}
