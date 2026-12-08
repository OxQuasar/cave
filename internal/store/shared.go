package store

import (
	"context"
	"database/sql"
)

// SharedAISource labels usage of Cave's shared AI account in ai_usage.
const SharedAISource = "shared"

// MemberUsage is one approved member's shared-account access and token totals.
type MemberUsage struct {
	Profile
	Email                                           string
	SharedAI                                        bool
	Calls, SharedInput, SharedOutput, Input, Output int64
}

func (s *Store) SharedAIAllowed(ctx context.Context, userID string) (bool, error) {
	var allowed bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_ai_members m JOIN users u ON u.id = m.user_id
		WHERE m.user_id = $1 AND u.approved)`, userID).Scan(&allowed)
	return allowed, lookupError(err)
}

// SetSharedAI grants or revokes a member's use of the shared AI account.
func (s *Store) SetSharedAI(ctx context.Context, rootID, userID string, allowed bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return err
		}
		if !allowed {
			_, err := tx.ExecContext(ctx, `DELETE FROM shared_ai_members WHERE user_id = $1`, userID)
			return lookupError(err)
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO shared_ai_members (user_id, granted_by)
			SELECT id, $2 FROM users WHERE id = $1 AND approved ON CONFLICT (user_id) DO NOTHING`, userID, rootID)
		if err != nil {
			return lookupError(err)
		}
		if n, err := result.RowsAffected(); err != nil || n == 1 {
			return err
		}
		var granted bool // Not inserted: already granted, or not a member.
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_ai_members WHERE user_id = $1)`, userID).Scan(&granted); err != nil {
			return err
		}
		if !granted {
			return ErrNotFound
		}
		return nil
	})
}

// MemberUsage lists approved members for root admins; the caller must check the role.
func (s *Store) MemberUsage(ctx context.Context) ([]MemberUsage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id::text, u.alias, u.email, m.user_id IS NOT NULL, count(a.id),
		coalesce(sum(a.input_tokens) FILTER (WHERE a.source = $1), 0), coalesce(sum(a.output_tokens) FILTER (WHERE a.source = $1), 0),
		coalesce(sum(a.input_tokens), 0), coalesce(sum(a.output_tokens), 0)
		FROM users u LEFT JOIN shared_ai_members m ON m.user_id = u.id LEFT JOIN ai_usage a ON a.user_id = u.id
		WHERE u.approved GROUP BY u.id, m.user_id ORDER BY lower(u.alias), u.email`, SharedAISource)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (MemberUsage, error) {
		var m MemberUsage
		err := row.Scan(&m.ID, &m.Alias, &m.Email, &m.SharedAI, &m.Calls, &m.SharedInput, &m.SharedOutput, &m.Input, &m.Output)
		return m, err
	})
}

func checkRoot(ctx context.Context, tx *sql.Tx, rootID string) error {
	var isRoot bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN root_admin_emails r ON r.email = u.email
		WHERE u.id = $1 AND u.approved)`, rootID).Scan(&isRoot); err != nil {
		return lookupError(err)
	}
	if !isRoot {
		return ErrForbidden
	}
	return nil
}
