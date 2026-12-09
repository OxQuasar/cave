package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// SharedAISource labels usage of Cave's shared AI account in ai_usage.
const SharedAISource = "shared"

const (
	sharedCapSetting       = "shared_ai_weekly_cap"
	sharedAutoGrantSetting = "shared_ai_auto_grant"
)

func (s *Store) SharedAutoGrant(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM site_settings WHERE key = $1 AND value = 'yes')`, sharedAutoGrantSetting).Scan(&enabled)
	return enabled, err
}

func (s *Store) SetSharedAutoGrant(ctx context.Context, rootID string, enabled bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return err
		}
		value := "no"
		if enabled {
			value = "yes"
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO site_settings (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, sharedAutoGrantSetting, value)
		return err
	})
}

// ErrCapReached stops a member who used up this week's shared-account tokens.
var ErrCapReached = errors.New("shared account weekly token cap reached")

// MemberUsage is one approved member's shared-account access and token totals.
// Week counts shared input plus output tokens since Monday 00:00 UTC.
type MemberUsage struct {
	Profile
	Email                                                 string
	SharedAI, Suspended, RootAdmin                        bool
	OwnCap, Cap                                           int64 // Member override and effective cap; 0 means none.
	Calls, Week, SharedInput, SharedOutput, Input, Output int64
}

// SharedAllowance is a member's access to the shared account this week.
type SharedAllowance struct {
	Allowed   bool
	Cap, Used int64 // Cap 0 means no cap.
}

// Exhausted reports whether the member has used up this week's cap.
func (a SharedAllowance) Exhausted() bool { return a.Cap > 0 && a.Used >= a.Cap }

// weekStart is Monday 00:00 UTC of the current week, when caps reset.
func weekStart(now time.Time) time.Time {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

func (s *Store) SharedAllowance(ctx context.Context, userID string) (SharedAllowance, error) {
	var a SharedAllowance
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_ai_members m JOIN users u ON u.id = m.user_id WHERE m.user_id = $1 AND u.approved AND NOT u.suspended),
		coalesce((SELECT weekly_cap FROM shared_ai_members WHERE user_id = $1),
			(SELECT nullif(value, '')::bigint FROM site_settings WHERE key = $2), 0),
		coalesce((SELECT sum(input_tokens + output_tokens) FROM ai_usage WHERE user_id = $1 AND source = $3 AND created_at >= $4), 0)`,
		userID, sharedCapSetting, SharedAISource, weekStart(time.Now())).Scan(&a.Allowed, &a.Cap, &a.Used)
	return a, lookupError(err)
}

// SharedDefaultCap returns the weekly cap for members without their own; 0 means none.
func (s *Store) SharedDefaultCap(ctx context.Context) (int64, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM site_settings WHERE key = $1`, sharedCapSetting).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && value == "") {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(value, 10, 64)
}

// SetSharedDefaultCap sets the weekly cap for members without their own; 0 removes it.
func (s *Store) SetSharedDefaultCap(ctx context.Context, rootID string, cap int64) error {
	if cap < 0 {
		return ErrForbidden
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return err
		}
		value := ""
		if cap > 0 {
			value = strconv.FormatInt(cap, 10)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO site_settings (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, sharedCapSetting, value)
		return err
	})
}

// SetSharedCap sets a granted member's own weekly cap; 0 returns them to the default.
func (s *Store) SetSharedCap(ctx context.Context, rootID, userID string, cap int64) error {
	if cap < 0 {
		return ErrForbidden
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE shared_ai_members SET weekly_cap = nullif($2::bigint, 0) WHERE user_id = $1`, userID, cap)
		return changed(result, err, ErrNotFound)
	})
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
	defaultCap, err := s.SharedDefaultCap(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT u.id::text, u.alias, u.email, m.user_id IS NOT NULL, u.suspended,
		EXISTS (SELECT 1 FROM root_admin_emails r WHERE r.email = u.email), coalesce(m.weekly_cap, 0), count(a.id),
		coalesce(sum(a.input_tokens + a.output_tokens) FILTER (WHERE a.source = $1 AND a.created_at >= $2), 0),
		coalesce(sum(a.input_tokens) FILTER (WHERE a.source = $1), 0), coalesce(sum(a.output_tokens) FILTER (WHERE a.source = $1), 0),
		coalesce(sum(a.input_tokens), 0), coalesce(sum(a.output_tokens), 0)
		FROM users u LEFT JOIN shared_ai_members m ON m.user_id = u.id LEFT JOIN ai_usage a ON a.user_id = u.id
		WHERE u.approved GROUP BY u.id, m.user_id, m.weekly_cap ORDER BY lower(u.alias), u.email`, SharedAISource, weekStart(time.Now()))
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (MemberUsage, error) {
		var m MemberUsage
		err := row.Scan(&m.ID, &m.Alias, &m.Email, &m.SharedAI, &m.Suspended, &m.RootAdmin, &m.OwnCap, &m.Calls, &m.Week, &m.SharedInput, &m.SharedOutput, &m.Input, &m.Output)
		m.Cap = m.OwnCap
		if m.Cap == 0 {
			m.Cap = defaultCap
		}
		return m, err
	})
}

func checkRoot(ctx context.Context, tx *sql.Tx, rootID string) error {
	var isRoot bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN root_admin_emails r ON r.email = u.email
		WHERE u.id = $1 AND u.approved AND NOT u.suspended)`, rootID).Scan(&isRoot); err != nil {
		return lookupError(err)
	}
	if !isRoot {
		return ErrForbidden
	}
	return nil
}
