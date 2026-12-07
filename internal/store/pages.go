package store

import (
	"context"
	"database/sql"
	"errors"
)

const pageColumns = `p.id::text, p.slug, p.title, p.kind, COALESCE(p.owner_id::text, ''), p.live_id::text`

func scanPage(row scanner) (Page, error) {
	var p Page
	err := row.Scan(&p.ID, &p.Slug, &p.Title, &p.Kind, &p.OwnerID, &p.LiveID)
	return p, lookupError(err)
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

func (s *Store) PersonalPage(ctx context.Context, userID string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.owner_id = $1 AND p.kind = 'personal'`, userID))
}

func (s *Store) IsAdmin(ctx context.Context, pageID, userID string) (bool, error) {
	var admin bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)`, pageID, userID).Scan(&admin)
	return admin, lookupError(err)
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
		SELECT 1 FROM users u WHERE u.id = $2 AND (p.kind = 'shared' OR p.owner_id = u.id))`)
}

func reviewerPage(ctx context.Context, q queryer, pageID, reviewerID, lock string) (Page, error) {
	return permittedPage(ctx, q, pageID, reviewerID, lock, `p.kind = 'shared' AND EXISTS (
		SELECT 1 FROM page_admins a WHERE a.page_id = p.id AND a.user_id = $2)`)
}

func permittedPage(ctx context.Context, q queryer, pageID, userID, lock, permission string) (Page, error) {
	var p Page
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT `+pageColumns+`, `+permission+` FROM pages p WHERE p.id = $1`+lock, pageID, userID).
		Scan(&p.ID, &p.Slug, &p.Title, &p.Kind, &p.OwnerID, &p.LiveID, &allowed)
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

// RecentPublicProjects supplies the directory with a short list of public postings.
func (s *Store) RecentPublicProjects(ctx context.Context, slug string, limit int) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects
		WHERE NOT hidden AND page_id = (SELECT id FROM pages WHERE slug = $1 AND kind = 'shared')
		ORDER BY created_at DESC, id DESC LIMIT $2`, slug, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanProject)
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

// SaveProject ignores the submitted Hidden flag. Only HideProject can change it.
func (s *Store) SaveProject(ctx context.Context, p Project) (Project, error) {
	var row *sql.Row
	if p.ID == "" {
		row = s.db.QueryRowContext(ctx, `INSERT INTO projects (page_id, author_id, title, description, needs, contact)
			SELECT pg.id, u.id, $3, $4, $5, $6 FROM pages pg CROSS JOIN users u
			WHERE pg.id = $1 AND pg.kind = 'shared' AND u.id = $2 RETURNING `+projectColumns,
			p.PageID, p.AuthorID, p.Title, p.Description, p.Needs, p.Contact)
	} else {
		row = s.db.QueryRowContext(ctx, `UPDATE projects SET title = $3, description = $4, needs = $5, contact = $6
			WHERE page_id = $1 AND author_id = $2 AND id = $7
			AND EXISTS (SELECT 1 FROM pages pg WHERE pg.id = $1 AND pg.kind = 'shared') RETURNING `+projectColumns,
			p.PageID, p.AuthorID, p.Title, p.Description, p.Needs, p.Contact, p.ID)
	}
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
