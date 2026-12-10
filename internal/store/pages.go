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

const pageColumns = `p.id::text, p.slug, p.title, p.kind, COALESCE(p.owner_id::text, ''), p.live_id::text, p.about, COALESCE(p.creator_id::text, ''), COALESCE(p.published_id::text, '')`

func scanPage(row scanner) (Page, error) {
	var p Page
	err := row.Scan(p.columns()...)
	return p, lookupError(err)
}

func (p *Page) columns() []any {
	return []any{&p.ID, &p.Slug, &p.Title, &p.Kind, &p.OwnerID, &p.LiveID, &p.About, &p.CreatorID, &p.PublishedID}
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

const WeeklyCommunityLimit = 5

var ErrCommunityLimit = errors.New("weekly community creation limit reached")

// CreateCommunity adds a shared page seeded with files and makes its creator
// the first page admin. Community names are unique, ignoring case.
func (s *Store) CreateCommunity(ctx context.Context, userID, name, about string, files map[string]string) (Page, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Page, error) {
		// Serialize creation so the name and slug checks hold until commit.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(902104, 0)`); err != nil {
			return Page{}, err
		}
		var member, taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND approved),
			EXISTS(SELECT 1 FROM pages WHERE kind = 'shared' AND lower(title) = lower($2))`, userID, name).Scan(&member, &taken); err != nil {
			return Page{}, lookupError(err)
		}
		if !member {
			return Page{}, ErrForbidden
		}
		if taken {
			return Page{}, ErrConflict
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

const projectColumns = `id::text, page_id::text, author_id::text, title, description, needs, contact, hidden`

func scanProject(row scanner) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.PageID, &p.AuthorID, &p.Title, &p.Description, &p.Needs, &p.Contact, &p.Hidden)
	return p, err
}

// Projects lists projects on a shared page. The caller must authorize hidden reads.
func (s *Store) Projects(ctx context.Context, pageID string, includeHidden bool) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects
		WHERE page_id = $1 AND ($2 OR NOT hidden) AND EXISTS (SELECT 1 FROM pages p WHERE p.id = $1 AND p.kind = 'shared')
		ORDER BY created_at, id`, pageID, includeHidden)
	if err != nil {
		return nil, lookupError(err)
	}
	projects, err := collect(rows, scanProject)
	return projects, lookupError(err)
}

func (s *Store) PublicProjects(ctx context.Context, pageID string, limit, offset int) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectColumns+`, created_at,
		(SELECT alias FROM users WHERE users.id=projects.author_id) FROM projects WHERE page_id=$1 AND NOT hidden
		AND EXISTS (SELECT 1 FROM pages WHERE id=$1 AND kind='shared') ORDER BY created_at,id LIMIT $2 OFFSET $3`, pageID, limit, offset)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (Project, error) {
		var p Project
		var alias string
		err := row.Scan(&p.ID, &p.PageID, &p.AuthorID, &p.Title, &p.Description, &p.Needs, &p.Contact, &p.Hidden, &p.CreatedAt, &alias)
		p.Alias = (Profile{ID: p.AuthorID, Alias: alias}).DisplayAlias()
		return p, err
	})
}

// PublicProjectTitles is the bounded public projection used by chat. Never
// include hidden posts, contact fields, or authors' account data.
func (s *Store) PublicProjectTitles(ctx context.Context, pageID string) ([]string, bool, error) {
	const limit = 24
	rows, err := s.db.QueryContext(ctx, `SELECT title FROM projects WHERE page_id = $1 AND NOT hidden
		AND EXISTS (SELECT 1 FROM pages p WHERE p.id = $1 AND p.kind = 'shared') ORDER BY created_at, id LIMIT $2`, pageID, limit+1)
	if err != nil {
		return nil, false, lookupError(err)
	}
	titles, err := collect(rows, func(r scanner) (string, error) {
		var title string
		err := r.Scan(&title)
		return title, err
	})
	return titles[:min(len(titles), limit)], len(titles) > limit, err
}

func insertProject(ctx context.Context, q queryer, p Project) (Project, error) {
	return projectWrite(q.QueryRowContext(ctx, `INSERT INTO projects (page_id, author_id, title, description, needs, contact)
		SELECT pg.id, u.id, $3, $4, $5, $6 FROM pages pg CROSS JOIN users u
		WHERE pg.id = $1 AND pg.kind = 'shared' AND u.id = $2 RETURNING `+projectColumns,
		p.PageID, p.AuthorID, p.Title, p.Description, p.Needs, p.Contact))
}

// SaveProject ignores the submitted Hidden flag. Only HideProject can change it.
func (s *Store) SaveProject(ctx context.Context, p Project) (Project, error) {
	if p.ID == "" {
		return insertProject(ctx, s.db, p)
	}
	return projectWrite(s.db.QueryRowContext(ctx, `UPDATE projects SET title = $3, description = $4, needs = $5, contact = $6
		WHERE page_id = $1 AND author_id = $2 AND id = $7
		AND EXISTS (SELECT 1 FROM pages pg WHERE pg.id = $1 AND pg.kind = 'shared') RETURNING `+projectColumns,
		p.PageID, p.AuthorID, p.Title, p.Description, p.Needs, p.Contact, p.ID))
}

func projectWrite(row scanner) (Project, error) {
	out, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrForbidden
	}
	return out, lookupError(err)
}

func (s *Store) HideProject(ctx context.Context, pageID, projectID, userID string) error {
	var allowed, hidden bool
	err := s.db.QueryRowContext(ctx, `WITH permitted AS (
		SELECT 1 FROM page_admins a JOIN pages p ON p.id = a.page_id
		WHERE a.page_id = $1 AND a.user_id = $3 AND p.kind = 'shared'
	), updated AS (
		UPDATE projects SET hidden = true WHERE page_id = $1 AND id = $2
		AND EXISTS (SELECT 1 FROM permitted) RETURNING id
	)
	SELECT EXISTS (SELECT 1 FROM permitted), EXISTS (SELECT 1 FROM updated)`, pageID, projectID, userID).Scan(&allowed, &hidden)
	if err != nil {
		return lookupError(err)
	}
	if !allowed {
		return ErrForbidden
	}
	if !hidden {
		return ErrNotFound
	}
	return nil
}
