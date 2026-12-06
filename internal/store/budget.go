package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// MVP has one event. Its first reservation pins the ledger currency. Profiles
// share the same caps rather than letting a profile change bypass prior spend.
// An uncertain commit returns the attempted ID with the error for reconciliation;
// a caller must not make a provider request when err is non-nil.
func (s *Store) Reserve(ctx context.Context, userID, profile, currency string, units, userCap, eventCap int64) (string, error) {
	profile = strings.TrimSpace(profile)
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if profile == "" || currency == "" || units < 0 || userCap < 0 || eventCap < 0 {
		return "", ErrBudget
	}
	var attemptedID string
	id, err := transact(ctx, s.db, func(tx *sql.Tx) (string, error) {
		pinned, err := lockBudget(ctx, tx)
		if err != nil {
			return "", err
		}
		if pinned.Valid && pinned.String != currency {
			return "", ErrBudget
		}
		var fits bool
		// sum(bigint) uses PostgreSQL numeric, so even an already overdrawn
		// ledger cannot overflow before the cap comparison.
		if err := tx.QueryRowContext(ctx, `SELECT
			COALESCE(sum(COALESCE(actual_units, reserved_units)) FILTER (WHERE user_id = $1), 0) + $2::bigint <= $3::bigint
			AND COALESCE(sum(COALESCE(actual_units, reserved_units)), 0) + $2::bigint <= $4::bigint
			AND NOT COALESCE(bool_or(actual_units > reserved_units AND profile = $5), false)
			FROM budget_reservations`, userID, units, userCap, eventCap, profile).Scan(&fits); err != nil {
			return "", lookupError(err)
		}
		if !fits {
			return "", ErrBudget
		}
		if !pinned.Valid {
			if _, err := tx.ExecContext(ctx, `UPDATE event_budget SET currency = $1 WHERE singleton`, currency); err != nil {
				return "", err
			}
		}
		var id string
		err = tx.QueryRowContext(ctx, `INSERT INTO budget_reservations (user_id, profile, reserved_units)
			SELECT id, $2, $3 FROM users WHERE id = $1 RETURNING id::text`, userID, profile, units).Scan(&id)
		if err != nil {
			return "", lookupError(err)
		}
		attemptedID = id
		return id, nil
	})
	if err != nil && attemptedID != "" {
		return attemptedID, fmt.Errorf("commit reservation %s: %w", attemptedID, err)
	}
	return id, err
}

// Settle records actual usage once. Retrying with the same actual amount is
// safe. If actual exceeds the reservation it is still recorded, but ErrBudget
// tells the caller to stop the run rather than make another provider request.
func (s *Store) Settle(ctx context.Context, reservationID string, actualUnits int64) error {
	if actualUnits < 0 {
		return ErrBudget
	}
	overrun, err := transact(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		if _, err := lockBudget(ctx, tx); err != nil {
			return false, err
		}
		var reserved int64
		var actual sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT reserved_units, actual_units FROM budget_reservations WHERE id = $1`, reservationID).Scan(&reserved, &actual); err != nil {
			return false, lookupError(err)
		}
		if actual.Valid {
			if actual.Int64 != actualUnits {
				return false, ErrConflict
			}
			return actualUnits > reserved, nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE budget_reservations SET actual_units = $2 WHERE id = $1 AND actual_units IS NULL`, reservationID, actualUnits)
		return actualUnits > reserved, changed(result, err, ErrConflict)
	})
	if err != nil {
		return err
	}
	if overrun {
		return ErrBudget
	}
	return nil
}

func lockBudget(ctx context.Context, tx *sql.Tx) (sql.NullString, error) {
	var currency sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT currency FROM event_budget WHERE singleton FOR UPDATE`).Scan(&currency)
	return currency, err
}
