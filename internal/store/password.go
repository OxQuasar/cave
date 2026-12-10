package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type EmailFlow string

const (
	EmailSignup EmailFlow = "signup"
	EmailReset  EmailFlow = "reset"
)

// Separate account states eligible for verification from those eligible for
// recovery. In particular, an existing member cannot sign in via a signup link.
func emailFlowStatus(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, email string, flow EmailFlow) (eligible, member bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT NOT coalesce(u.suspended, false) AND CASE $2::text
		WHEN 'signup' THEN r.email IS NULL AND u.password_hash IS NULL AND NOT coalesce(u.approved, false) AND e.user_id IS NULL
		WHEN 'reset' THEN r.email IS NOT NULL OR coalesce(u.approved, false) OR e.user_id IS NOT NULL
		ELSE false END, coalesce(u.approved, false) OR r.email IS NOT NULL
		FROM (SELECT $1::text AS email) address
		LEFT JOIN users u ON u.email = address.email
		LEFT JOIN entry_applications e ON e.user_id = u.id
		LEFT JOIN root_admin_emails r ON r.email = address.email`, email, flow).Scan(&eligible, &member)
	return
}

func (s *Store) EmailFlowStatus(ctx context.Context, email string, flow EmailFlow) (eligible, member bool, err error) {
	return emailFlowStatus(ctx, s.db, normalizeEmail(email), flow)
}

func (s *Store) IssueEmailToken(ctx context.Context, email string, flow EmailFlow, tokenHash []byte, expires time.Time) error {
	email = normalizeEmail(email)
	if email == "" || len(tokenHash) == 0 {
		return ErrForbidden
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := lockEmail(ctx, tx, email); err != nil {
			return err
		}
		if err := requireEmailFlow(ctx, tx, email, flow); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_email_tokens WHERE expires_at <= now()`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO account_email_tokens (token_hash, email, purpose, expires_at) VALUES ($1,$2,$3,$4)`, tokenHash, email, flow, expires.UTC())
		return err
	})
}

func requireEmailFlow(ctx context.Context, tx *sql.Tx, email string, flow EmailFlow) error {
	eligible, _, err := emailFlowStatus(ctx, tx, email, flow)
	if err == nil && !eligible {
		return ErrNotFound
	}
	return err
}

// CheckEmailToken avoids expensive password work for an invalid reset proof.
// The write transaction still checks the proof again before using it.
func (s *Store) CheckEmailToken(ctx context.Context, flow EmailFlow, hash []byte, now time.Time) error {
	var email string
	err := s.db.QueryRowContext(ctx, `SELECT email FROM account_email_tokens WHERE token_hash = $1 AND purpose = $2 AND expires_at > $3`, hash, flow, now.UTC()).Scan(&email)
	return lookupError(err)
}

// Lock the address before consuming the proof, in the same order as reset,
// signup, admission and suspension. A failure leaves no partial account change.
func consumeEmailToken(ctx context.Context, tx *sql.Tx, flow EmailFlow, hash []byte, now time.Time) (string, error) {
	var email string
	err := tx.QueryRowContext(ctx, `SELECT email FROM account_email_tokens WHERE token_hash = $1 AND purpose = $2 AND expires_at > $3`, hash, flow, now.UTC()).Scan(&email)
	if err != nil {
		return "", lookupError(err)
	}
	if err := lockEmail(ctx, tx, email); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM account_email_tokens WHERE token_hash = $1 AND purpose = $2 AND expires_at > GREATEST($3, clock_timestamp())`, hash, flow, now.UTC())
	if err := changed(result, err, ErrNotFound); err != nil {
		return "", err
	}
	return email, requireEmailFlow(ctx, tx, email, flow)
}

func (s *Store) VerifySignup(ctx context.Context, proofHash, sessionHash, previous []byte, now, expires time.Time) (User, error) {
	if len(sessionHash) == 0 || !expires.After(now) {
		return User{}, ErrForbidden
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (User, error) {
		email, err := consumeEmailToken(ctx, tx, EmailSignup, proofHash, now)
		if err != nil {
			return User{}, err
		}
		u := User{Email: email}
		err = tx.QueryRowContext(ctx, `INSERT INTO users (email) VALUES ($1) ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
			RETURNING id::text, share_email`, email).Scan(&u.ID, &u.ShareEmail)
		if err != nil {
			return User{}, err
		}
		return u, insertSession(ctx, tx, u.ID, sessionHash, previous, expires)
	})
}

// PasswordHash never distinguishes an unavailable account from one without a password.
func (s *Store) PasswordHash(ctx context.Context, email string) ([]byte, error) {
	var hash []byte
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE email = $1 AND NOT suspended`, normalizeEmail(email)).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return hash, err
}

// SignInPassword accepts only the hash the caller verified. A concurrent reset
// cannot be followed by a new session established using the previous password.
func (s *Store) SignInPassword(ctx context.Context, email string, verifiedHash, sessionHash, previous []byte, expires time.Time) (User, error) {
	if len(verifiedHash) == 0 || len(sessionHash) == 0 {
		return User{}, ErrForbidden
	}
	email = normalizeEmail(email)
	return transact(ctx, s.db, func(tx *sql.Tx) (User, error) {
		if err := lockEmail(ctx, tx, email); err != nil {
			return User{}, err
		}
		u := User{Email: email}
		err := tx.QueryRowContext(ctx, `SELECT id::text, alias, about_me, approved,
			EXISTS (SELECT 1 FROM root_admin_emails WHERE email = $1), share_email
			FROM users WHERE email = $1 AND password_hash = $2 AND NOT suspended`, email, verifiedHash).
			Scan(&u.ID, &u.Alias, &u.AboutMe, &u.Approved, &u.RootAdmin, &u.ShareEmail)
		if err != nil {
			return User{}, lookupError(err)
		}
		return u, insertSession(ctx, tx, u.ID, sessionHash, previous, expires)
	})
}

func insertSession(ctx context.Context, tx *sql.Tx, userID string, hash, previous []byte, expires time.Time) error {
	if len(previous) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE session_hash = $1`, previous); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO sessions (session_hash, user_id, expires_at) VALUES ($1,$2,$3)`, hash, userID, expires.UTC())
	return err
}

// ResetPassword replaces the password and revokes browser sessions and all
// outstanding email proofs, without authenticating the reset browser.
func (s *Store) ResetPassword(ctx context.Context, proofHash, passwordHash []byte, now time.Time) ([][]byte, error) {
	if len(passwordHash) == 0 {
		return nil, ErrForbidden
	}
	return transact(ctx, s.db, func(tx *sql.Tx) ([][]byte, error) {
		// Coordinate first-time root recovery with SetRootAdmins, using the
		// same table-before-email lock order.
		if _, err := tx.ExecContext(ctx, `LOCK TABLE root_admin_emails IN SHARE MODE`); err != nil {
			return nil, err
		}
		email, err := consumeEmailToken(ctx, tx, EmailReset, proofHash, now)
		if err != nil {
			return nil, err
		}
		var id, alias, about string
		var approved, root bool
		err = tx.QueryRowContext(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, $2)
			ON CONFLICT (email) DO UPDATE SET password_hash = EXCLUDED.password_hash RETURNING id::text, alias, about_me, approved,
			EXISTS (SELECT 1 FROM root_admin_emails WHERE email = $1)`, email, passwordHash).Scan(&id, &alias, &about, &approved, &root)
		if err != nil {
			return nil, err
		}
		// A configured root can bootstrap after verifying email and setting a password.
		if root && !approved {
			err := tx.QueryRowContext(ctx, `UPDATE entry_applications SET status = 'approved', reviewed_by = $1, reviewed_at = now()
				WHERE user_id = $1 RETURNING alias, CASE WHEN publish_intro THEN intro ELSE '' END`, id).Scan(&alias, &about)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if err := admitMember(ctx, tx, id, email, alias, about); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_email_tokens WHERE email = $1`, email); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `DELETE FROM sessions WHERE user_id = $1 RETURNING session_hash`, id)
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
