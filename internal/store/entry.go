package store

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
)

type Entry struct {
	UserID, Email, Alias, Intro string
}

type EntryQueue struct {
	Pending, Unsent []Entry
}

// SetRootAdmins replaces the root list from configuration. Shared-page grants
// live separately and are unaffected by changes to this list.
func (s *Store) SetRootAdmins(ctx context.Context, emails []string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `LOCK TABLE root_admin_emails IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM root_admin_emails`); err != nil {
			return err
		}
		for _, raw := range emails {
			email := normalizeEmail(raw)
			if email == "" {
				continue
			}
			if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
				return errors.New("invalid address in CAVE_ROOT_ADMIN_EMAILS")
			}
			if err := lockEmail(ctx, tx, email); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO root_admin_emails (email) VALUES ($1) ON CONFLICT DO NOTHING`, email); err != nil {
				return err
			}
			// Only server configuration can appoint root admins. Do not let an
			// older suspension lock out a newly configured root administrator.
			if _, err := tx.ExecContext(ctx, `UPDATE users SET suspended = false WHERE email = $1 AND suspended`, email); err != nil {
				return err
			}
		}
		return nil
	})
}

type RootAdmin struct {
	Profile
	Email string
}

// RootAdmins lists configured root grants, including those without an active
// member account. The caller must authorize this read because it includes emails.
func (s *Store) RootAdmins(ctx context.Context) ([]RootAdmin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.email, coalesce(u.id::text, ''), coalesce(u.alias, '')
		FROM root_admin_emails r LEFT JOIN users u ON u.email = r.email AND u.approved ORDER BY r.email`)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (RootAdmin, error) {
		var admin RootAdmin
		return admin, row.Scan(&admin.Email, &admin.ID, &admin.Alias)
	})
}

func admitMember(ctx context.Context, tx *sql.Tx, userID, email, alias, aboutMe string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET approved = true, alias = $2, about_me = $3,
		notifications_seen = (SELECT coalesce(max(id), 0) FROM notifications) WHERE id = $1`, userID, alias, aboutMe); err != nil {
		return err
	}
	if err := ensurePersonalPage(ctx, tx, userID); err != nil {
		return err
	}
	// Serialize against shared-admin seeding without taking the email lock
	// here: every caller already holds it before locking the user row.
	if err := recordHackerHouseCreator(ctx, tx, email); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO page_admins (page_id, user_id)
		SELECT page_id, $1 FROM seed_admins WHERE email = $2 ON CONFLICT DO NOTHING`, userID, email); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO shared_ai_members (user_id)
		SELECT $1 FROM site_settings WHERE key = $2 AND value = 'yes' ON CONFLICT DO NOTHING`, userID, sharedAutoGrantSetting)
	return err
}

func (s *Store) EntryStatus(ctx context.Context, userID string) (string, error) {
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM entry_applications WHERE user_id = $1`, userID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

type EntryOptions struct {
	RequireApproval bool
	ShareEmail      bool
	PasswordHash    []byte
	SessionHash     []byte
}

// SubmitEntry sets the password and saves the application together. In open
// mode it also admits the member and creates their page.
func (s *Store) SubmitEntry(ctx context.Context, userID, alias, intro, lang string, options EntryOptions) error {
	if len(options.PasswordHash) == 0 || len(options.SessionHash) == 0 {
		return ErrForbidden
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var email string
		if err := tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
			return lookupError(err)
		}
		if err := lockEmail(ctx, tx, email); err != nil {
			return err
		}
		status := "pending"
		if !options.RequireApproval {
			status = "approved"
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO entry_applications (user_id, alias, intro, lang, status, publish_intro)
			SELECT u.id, $2, $3, $4, $5, true FROM users u JOIN sessions s ON s.user_id = u.id
			WHERE u.id = $1 AND NOT u.approved AND NOT u.suspended AND u.password_hash IS NULL
			AND s.session_hash = $6 AND s.expires_at > clock_timestamp() FOR UPDATE OF u, s
			ON CONFLICT (user_id) DO NOTHING`, userID, alias, intro, lang, status, options.SessionHash)
		if err := changed(result, err, ErrConflict); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET share_email = $2, password_hash = $3 WHERE id = $1`, userID, options.ShareEmail, options.PasswordHash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = $1 AND session_hash <> $2`, userID, options.SessionHash); err != nil {
			return err
		}
		if !options.RequireApproval {
			return admitMember(ctx, tx, userID, email, alias, intro)
		}
		return nil
	})
}

func (s *Store) Entries(ctx context.Context) (EntryQueue, error) {
	var queue EntryQueue
	for _, group := range []struct {
		status string
		list   *[]Entry
	}{{"pending", &queue.Pending}, {"approved", &queue.Unsent}} {
		rows, err := s.db.QueryContext(ctx, `SELECT e.user_id::text, u.email, e.alias, e.intro
			FROM entry_applications e JOIN users u ON u.id = e.user_id
			WHERE e.status = $1 AND e.mail_sent_at IS NULL AND (e.status = 'pending' OR e.reviewed_by IS NOT NULL)
			ORDER BY e.submitted_at, e.user_id LIMIT 25`, group.status)
		if err != nil {
			return EntryQueue{}, err
		}
		*group.list, err = collect(rows, scanEntry)
		if err != nil {
			return EntryQueue{}, err
		}
	}
	return queue, nil
}

func scanEntry(row scanner) (Entry, error) {
	var entry Entry
	err := row.Scan(&entry.UserID, &entry.Email, &entry.Alias, &entry.Intro)
	return entry, lookupError(err)
}

func (s *Store) DecideEntry(ctx context.Context, rootID, userID string, approve bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRoot(ctx, tx, rootID); err != nil {
			return err
		}
		var email, alias, aboutMe string
		if err := tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
			return lookupError(err)
		}
		if err := lockEmail(ctx, tx, email); err != nil {
			return err
		}
		// Match sign-in and submission's order: user before application.
		var approved bool
		if err := tx.QueryRowContext(ctx, `SELECT approved FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&approved); err != nil {
			return lookupError(err)
		}
		if approved {
			return ErrConflict
		}
		status := "declined"
		if approve {
			status = "approved"
		}
		err := tx.QueryRowContext(ctx, `UPDATE entry_applications SET status = $3, reviewed_by = $1, reviewed_at = now()
			WHERE user_id = $2 AND status = 'pending' RETURNING alias, CASE WHEN publish_intro THEN intro ELSE '' END`,
			rootID, userID, status).Scan(&alias, &aboutMe)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil || !approve {
			return err
		}
		return admitMember(ctx, tx, userID, email, alias, aboutMe)
	})
}

// ClaimEntryMail prevents concurrent approval and retry requests from both
// sending. A failed or interrupted send can be retried after a minute.
func (s *Store) ClaimEntryMail(ctx context.Context, userID string) (email, lang string, err error) {
	err = s.db.QueryRowContext(ctx, `UPDATE entry_applications e SET mail_attempt_at = now()
		FROM users u WHERE e.user_id = $1 AND u.id = e.user_id AND e.status = 'approved' AND e.reviewed_by IS NOT NULL AND e.mail_sent_at IS NULL
		AND (e.mail_attempt_at IS NULL OR e.mail_attempt_at <= now() - interval '1 minute')
		RETURNING u.email, e.lang`, userID).Scan(&email, &lang)
	return email, lang, lookupError(err)
}

func (s *Store) MarkEntryMailSent(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE entry_applications SET mail_sent_at = now() WHERE user_id = $1 AND mail_sent_at IS NULL`, userID)
	return err
}
