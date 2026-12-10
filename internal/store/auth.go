package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/draft"
)

var eventFiles = map[string]string{
	"index.html": `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Hacker House</title>
<link rel="stylesheet" href="style.css"><main><h1>Hacker House</h1><p>Find collaborators and build something together.</p></main>
<script src="script.js" defer></script></html>
`,
	"style.css": "body { font: 1rem system-ui, sans-serif; color: #1c2333; background: #f8fafc; }\nmain { max-width: 42rem; margin: 3rem auto; padding: 1rem; }\n",
	"script.js": "// Add browser interactions here.\n",
}

var personalFiles = map[string]string{
	"index.html": `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>My page</title>
<link rel="stylesheet" href="style.css"><main><h1>My page</h1><p>A place to build and share.</p></main>
<script src="script.js" defer></script></html>
`,
	"style.css": `body {
  margin: 0;
  color: #36392e;
  background: #fbf9f2;
  font: 1rem/1.5 system-ui, sans-serif;
}
main {
  max-width: 44rem;
  margin: auto;
  padding: clamp(1.8rem, 7vw, 4rem);
}
main::before {
  content: "";
  display: block;
  width: 2.25rem;
  margin-bottom: 1.5rem;
  border-top: 3px solid #a75a3c;
}
h1 {
  margin: 0;
  font: 500 clamp(2.8rem, 9vw, 5rem)/1.08 Georgia, serif;
  letter-spacing: -.055em;
}
p { margin: .8rem 0 0; }
`,
	"script.js": "// Add browser interactions here.\n",
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

const ForumSlug = "forum"

var forumFiles = map[string]string{
	"index.html": `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Forum</title>
<main><h1>Forum</h1><p>The shared page for Cave's public discussion forum.</p></main></html>
`,
}

// Seed is additive and idempotent: it doesn't overwrite shared files or create a
// user/session. A newly seeded admin email gets the shared-page grant now if
// approved, otherwise on admission; a later step-down sticks.
func (s *Store) Seed(ctx context.Context, adminEmail string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		email := normalizeEmail(adminEmail)
		for _, page := range []struct {
			slug, title, about string
			files              map[string]string
		}{{"hacker-house", "Hacker House", hackerHouseAbout, eventFiles}, {ForumSlug, "Forum", "", forumFiles}} {
			if err := seedSharedPage(ctx, tx, page.slug, page.title, page.about, email, page.files); err != nil {
				return err
			}
		}
		return nil
	})
}

func seedSharedPage(ctx context.Context, tx *sql.Tx, slug, title, about, email string, files map[string]string) error {
	var pageID, liveID string
	err := tx.QueryRowContext(ctx, `
		INSERT INTO pages (slug, title, about, kind, live_id)
		VALUES ($1, $2, $3, 'shared', gen_random_uuid())
		ON CONFLICT (slug) DO NOTHING RETURNING id::text, live_id::text`, slug, title, about).Scan(&pageID, &liveID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `SELECT id::text FROM pages WHERE slug = $1 AND kind = 'shared'`, slug).Scan(&pageID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // Members deleted this community; don't revive it.
		}
	} else if err == nil {
		files = maps.Clone(files)
		if err = draft.StarterCommunity(files, bodyKind("shared", slug)); err == nil {
			err = seedRevision(ctx, tx, pageID, liveID, files)
		}
	}
	if err != nil || email == "" {
		return err
	}
	if err := lockEmail(ctx, tx, email); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO seed_admins (page_id, email) VALUES ($1, $2) ON CONFLICT DO NOTHING`, pageID, email)
	if err != nil {
		return err
	}
	// Grant once: a seeded admin who later steps down stays stepped down.
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if slug == "hacker-house" {
		if err := recordHackerHouseCreator(ctx, tx, email); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO page_admins (page_id, user_id)
		SELECT $1, id FROM users WHERE email = $2 AND approved ON CONFLICT DO NOTHING`, pageID, email)
	return err
}

// On fresh installs the initial seed admin is the founder, but only after
// admission. Never transfer creator status when the configured email changes.
func recordHackerHouseCreator(ctx context.Context, tx *sql.Tx, email string) error {
	_, err := tx.ExecContext(ctx, `UPDATE pages p SET creator_id = u.id
		FROM seed_admins s JOIN users u ON u.email = s.email AND u.approved
		WHERE p.id = s.page_id AND p.slug = 'hacker-house' AND p.kind = 'shared' AND s.email = $1
		AND p.creator_id IS NULL AND NOT EXISTS (SELECT 1 FROM seed_admins other WHERE other.page_id = p.id AND other.email <> s.email)`, email)
	return err
}

func lockEmail(ctx context.Context, tx *sql.Tx, email string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(902103, hashtext($1))`, email)
	return err
}

func (s *Store) CreateLogin(ctx context.Context, email string, tokenHash []byte, expires time.Time) error {
	email = normalizeEmail(email)
	if email == "" || len(tokenHash) == 0 {
		return ErrForbidden
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := lockEmail(ctx, tx, email); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO login_tokens (token_hash, email, expires_at)
			SELECT $1, $2, $3 WHERE NOT EXISTS (SELECT 1 FROM users WHERE email = $2 AND suspended)`, tokenHash, email, expires.UTC())
		return changed(result, err, ErrSuspended)
	})
}

func (s *Store) ConsumeLogin(ctx context.Context, tokenHash, sessionHash, previousSessionHash []byte, now, sessionExpiry time.Time) (User, error) {
	if len(sessionHash) == 0 || !sessionExpiry.After(now) {
		return User{}, ErrForbidden
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (User, error) {
		var email string
		if err := tx.QueryRowContext(ctx, `SELECT email FROM login_tokens WHERE token_hash = $1 AND expires_at > $2`, tokenHash, now.UTC()).Scan(&email); err != nil {
			return User{}, lookupError(err)
		}
		// Take the email lock before deleting tokens, in the same order as suspension.
		if err := lockEmail(ctx, tx, email); err != nil {
			return User{}, err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM login_tokens WHERE token_hash = $1 AND email = $2 AND expires_at > GREATEST($3, clock_timestamp())`, tokenHash, email, now.UTC())
		if err := changed(result, err, ErrNotFound); err != nil {
			return User{}, err
		}
		var user User
		var suspended bool
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO users (email) VALUES ($1) ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
			RETURNING id::text, email, alias, about_me, approved,
				EXISTS(SELECT 1 FROM root_admin_emails WHERE email = $1), share_email, suspended`, email).
			Scan(&user.ID, &user.Email, &user.Alias, &user.AboutMe, &user.Approved, &user.RootAdmin, &user.ShareEmail, &suspended); err != nil {
			return User{}, err
		}
		if suspended {
			return User{}, ErrSuspended
		}
		// Configured roots can bootstrap only after verifying their own email.
		if !user.Approved && user.RootAdmin {
			err := tx.QueryRowContext(ctx, `UPDATE entry_applications SET status = 'approved',
				reviewed_by = $1, reviewed_at = now() WHERE user_id = $1
				RETURNING alias, CASE WHEN publish_intro THEN intro ELSE '' END`, user.ID).Scan(&user.Alias, &user.AboutMe)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return User{}, err
			}
			if err := admitMember(ctx, tx, user.ID, email, user.Alias, user.AboutMe); err != nil {
				return User{}, err
			}
			user.Approved = true
		}
		if len(previousSessionHash) != 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE session_hash = $1`, previousSessionHash); err != nil {
				return User{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sessions (session_hash, user_id, expires_at) VALUES ($1,$2,$3)`, sessionHash, user.ID, sessionExpiry.UTC())
		return user, err
	})
}

func ensurePersonalPage(ctx context.Context, tx *sql.Tx, userID string) error {
	var pageID, liveID string
	err := tx.QueryRowContext(ctx, `
		INSERT INTO pages (slug, title, kind, owner_id, live_id)
		VALUES ($1, 'My page', 'personal', $2, gen_random_uuid())
		ON CONFLICT (owner_id) DO NOTHING RETURNING id::text, live_id::text`, "personal-"+userID, userID).Scan(&pageID, &liveID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	files := maps.Clone(personalFiles)
	if err := draft.UpgradeBody(files, "personal"); err != nil {
		return err
	}
	return seedRevision(ctx, tx, pageID, liveID, files)
}

func (s *Store) SessionUser(ctx context.Context, sessionHash []byte, now time.Time) (User, time.Time, error) {
	var user User
	var expiry time.Time
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id::text, u.email, u.alias, u.about_me, u.approved, EXISTS(SELECT 1 FROM root_admin_emails WHERE email = u.email), u.share_email, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.session_hash = $1 AND s.expires_at > $2 AND NOT u.suspended`, sessionHash, now.UTC()).
		Scan(&user.ID, &user.Email, &user.Alias, &user.AboutMe, &user.Approved, &user.RootAdmin, &user.ShareEmail, &expiry)
	return user, expiry.UTC(), lookupError(err)
}

// MemberLogin keeps first-time and pending sign-ins on a separate mail budget.
func (s *Store) MemberLogin(ctx context.Context, email string) (bool, error) {
	var member bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1 AND approved)
		OR EXISTS(SELECT 1 FROM root_admin_emails WHERE email = $1)`, normalizeEmail(email)).Scan(&member)
	return member, err
}

func (s *Store) DeleteSession(ctx context.Context, sessionHash []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE session_hash = $1`, sessionHash)
	return err
}
