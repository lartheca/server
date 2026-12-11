package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type HomePreferences struct {
	Sections     []string `json:"sections"`
	Hidden       []string `json:"hidden"`
	AutoplayHero bool     `json:"autoplay_hero"`
}

func (p HomePreferences) Valid() bool {
	allowed := map[string]bool{"resume": true, "watchlist": true, "favorites": true, "recent": true}
	if len(p.Sections) != len(allowed) || p.Hidden == nil {
		return false
	}
	seen := map[string]bool{}
	for _, key := range p.Sections {
		if !allowed[key] || seen[key] {
			return false
		}
		seen[key] = true
	}
	seen = map[string]bool{}
	for _, key := range p.Hidden {
		if !allowed[key] || seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

func (s *Store) GetHomePreferences(ctx context.Context, session DeviceSession, unlock string, now time.Time) (HomePreferences, error) {
	var out HomePreferences
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return out, err
	}
	var raw string
	err = s.db.QueryRowContext(ctx, s.q("SELECT home_preferences FROM profiles WHERE id IN ("+ownProfileLanguageGuard+")"), args...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrSessionDenied
	}
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Store) SetHomePreferences(ctx context.Context, session DeviceSession, unlock string, p HomePreferences, now time.Time) error {
	if !p.Valid() {
		return ErrLibraryInvalid
	}
	args, err := profileLanguageArgs(session, unlock, now)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, s.q("UPDATE profiles SET home_preferences=? WHERE id IN ("+ownProfileLanguageGuard+")"), append([]any{string(raw)}, args...)...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrSessionDenied
	}
	return err
}
