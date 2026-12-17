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

const communitySlugColumn = `COALESCE((SELECT root.slug FROM pages root WHERE root.id=p.community_id), '')`

// Private children use a distinct database kind so older binaries don't treat
// them as public; trusted code uses the common shared-page editing model.
const communityPageKind = `p.kind IN ('shared','unpublished')`
const pageColumns = `p.id::text, p.slug, p.title, CASE WHEN p.kind='unpublished' THEN 'shared' ELSE p.kind END, COALESCE(p.owner_id::text, ''), COALESCE(p.live_id::text, ''), p.about, COALESCE(p.creator_id::text, ''), COALESCE(p.published_id::text, ''), p.open_join,
	COALESCE(p.parent_id::text, ''), COALESCE(p.community_id::text, ''), COALESCE(p.unpublished_owner_id::text, ''), ` + communitySlugColumn + `,
	COALESCE(p.public_slug, ''), COALESCE((SELECT root.public_slug FROM pages root WHERE root.id=p.community_id), ''), p.requested_url_slug`

func scanPage(row scanner) (Page, error) {
	var p Page
	err := row.Scan(p.columns()...)
	return p, lookupError(err)
}

func (p *Page) columns() []any {
	return []any{&p.ID, &p.Slug, &p.Title, &p.Kind, &p.OwnerID, &p.LiveID, &p.About, &p.CreatorID, &p.PublishedID, &p.OpenJoin,
		&p.ParentID, &p.CommunityID, &p.UnpublishedOwnerID, &p.CommunitySlug, &p.PublicSlug, &p.CommunityPublicSlug, &p.RequestedURLSlug}
}

func (s *Store) GetPage(ctx context.Context, id string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.id = $1`, id))
}

func (s *Store) GetPageBySlug(ctx context.Context, slug string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.slug = $1`, slug))
}

func (s *Store) CommunityRoot(ctx context.Context, slug string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p
		WHERE p.kind='shared' AND p.parent_id IS NULL AND (p.slug=$1 OR p.public_slug=$1)`, slug))
}

func (s *Store) SharedPages(ctx context.Context) ([]Page, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.kind = 'shared' AND p.parent_id IS NULL ORDER BY p.title, p.slug`)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPage)
}

func (s *Store) SetSharedAbout(ctx context.Context, pageID, adminID, about string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		p, err := reviewerPage(ctx, tx, pageID, adminID, pagePublish)
		if err != nil {
			return err
		}
		if p.IsUnpublished() {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `UPDATE pages SET about = $2 WHERE id = $1`, pageID, about)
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
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pages WHERE kind='shared' AND parent_id IS NULL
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
		p, err := reviewerPage(ctx, tx, pageID, adminID, pagePublish)
		if err != nil {
			return err
		}
		if p.IsUnpublished() {
			return ErrNotFound
		}
		if err := checkCommunityName(ctx, tx, name, pageID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE pages SET title=$2 WHERE id=$1`, pageID, name)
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
			used, err := slugUsed(ctx, tx, slug)
			if err != nil {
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

// p identifies the exact revision surface; a holds the root community role.
const adminOfPage = `a.page_id=COALESCE(p.community_id,p.id)`

func (s *Store) IsAdmin(ctx context.Context, pageID, userID string) (bool, error) {
	var admin bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pages p JOIN page_admins a ON `+adminOfPage+`
		WHERE p.id=$1 AND a.user_id=$2)`, pageID, userID).Scan(&admin)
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

// SQL counterpart to Page.MayEdit; p is the exact page and u the actor.
const draftPageOwnership = `(p.kind='shared' OR (p.kind='unpublished' AND p.unpublished_owner_id=u.id)
	OR (p.kind='personal' AND p.owner_id=u.id))`

const activeMemberDraft = `EXISTS (SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended AND ` + draftPageOwnership + `)`

func participantPage(ctx context.Context, q queryer, pageID, userID, lock string) (Page, error) {
	return permittedPage(ctx, q, pageID, userID, lock, `EXISTS (
		SELECT 1 FROM users u WHERE u.id=$2 AND NOT u.suspended AND `+draftPageOwnership+`)`)
}

// Operations that rely on a community role lock the root before the target.
// The root lock orders a descendant write with role changes and deletion;
// the target lock still orders changes to that page's exact revision.
func lockPageAuthority(ctx context.Context, tx *sql.Tx, pageID, lock string) error {
	var rootID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(community_id::text, '') FROM pages WHERE id=$1`, pageID).Scan(&rootID); err != nil {
		return lookupError(err)
	}
	if rootID != "" {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM pages p WHERE p.id=$1`+pagePin, rootID); err != nil {
			return lookupError(err)
		}
	}
	_, err := tx.ExecContext(ctx, `SELECT 1 FROM pages p WHERE p.id=$1`+lock, pageID)
	return lookupError(err)
}

func reviewerPage(ctx context.Context, tx *sql.Tx, pageID, reviewerID, lock string) (Page, error) {
	// Recheck the role in a new statement after acquiring the locks.
	if err := lockPageAuthority(ctx, tx, pageID, lock); err != nil {
		return Page{}, err
	}
	return permittedPage(ctx, tx, pageID, reviewerID, pageRead, communityPageKind+` AND EXISTS (
		SELECT 1 FROM page_admins a JOIN users u ON u.id = a.user_id AND u.approved AND NOT u.suspended
		WHERE `+adminOfPage+` AND a.user_id = $2)`)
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
