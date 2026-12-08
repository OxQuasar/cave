package store

import (
	"context"
	"database/sql"
	"errors"
)

const sharedModelSetting = "shared_ai_model"

// ModelChoice returns the member's model for a credential kind, or "".
func (s *Store) ModelChoice(ctx context.Context, userID, source string) (string, error) {
	var model string
	err := s.db.QueryRowContext(ctx, `SELECT model FROM ai_model_choices WHERE user_id = $1 AND source = $2`, userID, source).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return model, lookupError(err)
}

// SetModelChoice requires the caller to validate model for source.
func (s *Store) SetModelChoice(ctx context.Context, userID, source, model string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO ai_model_choices (user_id, source, model) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, source) DO UPDATE SET model = EXCLUDED.model`, userID, source, model)
	return lookupError(err)
}

// SharedModel returns the root-chosen shared account model, or "".
func (s *Store) SharedModel(ctx context.Context) (string, error) {
	var model string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM site_settings WHERE key = $1`, sharedModelSetting).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return model, err
}

// SetSharedModel requires the caller to validate model against the shared account.
func (s *Store) SetSharedModel(ctx context.Context, rootID, model string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO site_settings (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, sharedModelSetting, model)
		return err
	})
}
