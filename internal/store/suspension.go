package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSuspended = errors.New("Cave account suspended")

// SetSuspended preserves the account, its data and grants. Resuming the account
// never revives an old browser session, account email link or paired agent.
func (s *Store) SetSuspended(ctx context.Context, rootID, userID string, suspended bool) ([][]byte, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) ([][]byte, error) {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return nil, err
		}
		var email string
		if err := tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = $1 AND approved`, userID).Scan(&email); err != nil {
			return nil, lookupError(err)
		}
		if err := lockEmail(ctx, tx, email); err != nil {
			return nil, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE users u SET suspended = $2 WHERE u.id = $1 AND u.approved
			AND NOT EXISTS (SELECT 1 FROM root_admin_emails r WHERE r.email = u.email)`, userID, suspended)
		if err := changed(result, err, ErrForbidden); err != nil || !suspended {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_email_tokens WHERE email = $1`, email); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_connections WHERE user_id = $1`, userID); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `DELETE FROM sessions WHERE user_id = $1 RETURNING session_hash`, userID)
		if err != nil {
			return nil, err
		}
		return collect(rows, func(row scanner) ([]byte, error) {
			var hash []byte
			err := row.Scan(&hash)
			return hash, err
		})
	})
}
