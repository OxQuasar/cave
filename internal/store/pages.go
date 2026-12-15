package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const pageColumns = `p.id::text, p.slug, p.title, p.kind, COALESCE(p.owner_id::text, ''), COALESCE(p.live_id::text, ''), p.about, COALESCE(p.creator_id::text, ''), COALESCE(p.published_id::text, ''), p.open_join`

func scanPage(row scanner) (Page, error) {
	var p Page
	err := row.Scan(p.columns()...)
	return p, lookupError(err)
}

func (p *Page) columns() []any {
	return []any{&p.ID, &p.Slug, &p.Title, &p.Kind, &p.OwnerID, &p.LiveID, &p.About, &p.CreatorID, &p.PublishedID, &p.OpenJoin}
}

func (s *Store) GetPage(ctx context.Context, id string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.id = $1`, id))
}

func (s *Store) GetPageBySlug(ctx context.Context, slug string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.slug = $1`, slug))
}

func (s *Store) SharedPages(ctx context.Context) ([]Page, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.kind = 'shared' ORDER BY p.title, p.slug`)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPage)
}

func (s *Store) SetSharedAbout(ctx context.Context, pageID, adminID, about string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := reviewerPage(ctx, tx, pageID, adminID, pagePublish); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE pages SET about = $2 WHERE id = $1`, pageID, about)
		return err
	})
}

// Renames and creation share a lock so their case-insensitive name checks
// stay valid until commit. Slugs are assigned on creation and never renamed.
func lockCommunityNames(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(902104, 0)`)
	return err
}

func checkCommunityName(ctx context.Context, tx *sql.Tx, name, exceptID string) error {
	var taken bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pages WHERE kind='shared'
		AND lower(title)=lower($1) AND id IS DISTINCT FROM NULLIF($2, '')::uuid)`, name, exceptID).Scan(&taken)
	if err == nil && taken {
		return ErrConflict
	}
	return err
}

func (s *Store) SetSharedName(ctx context.Context, pageID, adminID, name string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := lockCommunityNames(ctx, tx); err != nil {
			return err
		}
		if _, err := reviewerPage(ctx, tx, pageID, adminID, pagePublish); err != nil {
			return err
		}
		if err := checkCommunityName(ctx, tx, name, pageID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE pages SET title=$2 WHERE id=$1`, pageID, name)
		return err
	})
}

const WeeklyCommunityLimit = 5

var ErrCommunityLimit = errors.New("weekly community creation limit reached")

// CreateCommunity adds a shared page seeded with files and makes its creator
// the first page admin. Community names are unique, ignoring case.
func (s *Store) CreateCommunity(ctx context.Context, userID, name, about string, files map[string]string) (Page, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Page, error) {
		if err := lockCommunityNames(ctx, tx); err != nil {
			return Page{}, err
		}
		var member bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND approved)`, userID).Scan(&member); err != nil {
			return Page{}, lookupError(err)
		}
		if !member {
			return Page{}, ErrForbidden
		}
		if err := checkCommunityName(ctx, tx, name, ""); err != nil {
			return Page{}, err
		}
		// Charge the creator, not the current page admins. This rolls back with
		// an unsuccessful creation and is unaffected by later page deletion.
		result, err := tx.ExecContext(ctx, `INSERT INTO community_creation_quota AS q (user_id, week_start, used)
			VALUES ($1, $2, 1)
			ON CONFLICT (user_id) DO UPDATE SET week_start = EXCLUDED.week_start,
				used = CASE WHEN q.week_start = EXCLUDED.week_start THEN q.used + 1 ELSE 1 END
			WHERE q.week_start < EXCLUDED.week_start OR (q.week_start = EXCLUDED.week_start AND q.used < $3)`,
			userID, weekStart(time.Now()), WeeklyCommunityLimit)
		if err := changed(result, err, ErrCommunityLimit); err != nil {
			return Page{}, err
		}
		slug, err := freeSlug(ctx, tx, name)
		if err != nil {
			return Page{}, err
		}
		p, err := scanPage(tx.QueryRowContext(ctx, `INSERT INTO pages AS p (slug, title, about, kind, live_id, creator_id)
			VALUES ($1, $2, $3, 'shared', gen_random_uuid(), $4) RETURNING `+pageColumns, slug, name, about, userID))
		if err != nil {
			return Page{}, err
		}
		if err := seedRevision(ctx, tx, p.ID, p.LiveID, files); err != nil {
			return Page{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO page_admins (page_id, user_id) VALUES ($1, $2)`, p.ID, userID)
		return p, err
	})
}

var slugSeparators = regexp.MustCompile(`[^a-z0-9]+`)

// communitySlug keeps the ASCII letters and digits of a name, the only
// characters the preview origin accepts in /live/{slug}/.
func communitySlug(name string) string {
	folded := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFKD.String(strings.ToLower(name)))
	slug := strings.Trim(slugSeparators.ReplaceAllString(folded, "-"), "-")
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	return slug
}

// Matches ensurePersonalPage, including members who haven't joined yet.
var personalSlug = regexp.MustCompile(`^personal-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// freeSlug adds a random suffix when the name has no usable slug or the slug
// is taken or reserved.
func freeSlug(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	base := communitySlug(name)
	slug := base
	if personalSlug.MatchString(base) {
		slug = ""
	}
	if base == "" {
		base = "community"
	}
	for range 5 {
		if slug != "" {
			var used bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pages WHERE slug = $1)`, slug).Scan(&used); err != nil {
				return "", err
			}
			if !used {
				return slug, nil
			}
		}
		slug = base + "-" + strings.ToLower(rand.Text()[:6]) // base32: a-z, 2-7
	}
	return "", errors.New("no free community slug")
}

func (s *Store) PersonalPage(ctx context.Context, userID string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.owner_id = $1 AND p.kind = 'personal'`, userID))
}

func (s *Store) IsAdmin(ctx context.Context, pageID, userID string) (bool, error) {
	var admin bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)`, pageID, userID).Scan(&admin)
	return admin, lookupError(err)
}

// CommunityAdmins lists the public profiles of a shared page's current admins.
// The caller must authorize access to the admin panel.
func (s *Store) CommunityAdmins(ctx context.Context, pageID string) ([]Profile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id::text, u.alias
		FROM page_admins a JOIN users u ON u.id = a.user_id JOIN pages p ON p.id = a.page_id
		WHERE p.id = $1 AND p.kind = 'shared' AND u.approved
		ORDER BY lower(coalesce(nullif(u.alias, ''), 'member-' || left(u.id::text, 12))), u.id`, pageID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (Profile, error) {
		var p Profile
		return p, row.Scan(&p.ID, &p.Alias)
	})
}

// Page locks always precede draft or proposal locks. A shared lock pins live
// while reading/creating a draft; publication uses FOR NO KEY UPDATE.
const (
	pageRead    = ""
	pagePin     = " FOR SHARE OF p"
	pagePublish = " FOR NO KEY UPDATE OF p"
)

func participantPage(ctx context.Context, q queryer, pageID, userID, lock string) (Page, error) {
	return permittedPage(ctx, q, pageID, userID, lock, `EXISTS (
		SELECT 1 FROM users u WHERE u.id = $2 AND NOT u.suspended AND (p.kind = 'shared' OR p.owner_id = u.id))`)
}

func reviewerPage(ctx context.Context, tx *sql.Tx, pageID, reviewerID, lock string) (Page, error) {
	// Check the role in a new statement after acquiring the lock. A concurrent
	// removal may have committed while this operation was waiting.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM pages p WHERE p.id = $1`+lock, pageID); err != nil {
		return Page{}, lookupError(err)
	}
	return permittedPage(ctx, tx, pageID, reviewerID, pageRead, `p.kind = 'shared' AND EXISTS (
		SELECT 1 FROM page_admins a JOIN users u ON u.id = a.user_id AND u.approved AND NOT u.suspended
		WHERE a.page_id = p.id AND a.user_id = $2)`)
}

func permittedPage(ctx context.Context, q queryer, pageID, userID, lock, permission string) (Page, error) {
	var p Page
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT `+pageColumns+`, `+permission+` FROM pages p WHERE p.id = $1`+lock, pageID, userID).
		Scan(append(p.columns(), &allowed)...)
	if err != nil {
		return Page{}, lookupError(err)
	}
	if !allowed {
		return Page{}, ErrForbidden
	}
	return p, nil
}
