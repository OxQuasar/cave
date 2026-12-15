package store

import (
	"context"
	"database/sql"
)

// CommunitySubpage resolves a stable page key only inside its root community.
func (s *Store) CommunitySubpage(ctx context.Context, rootSlug, pageSlug string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p
		JOIN pages root ON root.id=p.community_id AND root.kind='shared'
		WHERE root.slug=$1 AND p.slug=$2 AND p.kind='shared'`, rootSlug, pageSlug))
}

func (s *Store) ChildPages(ctx context.Context, parentID string) ([]Page, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pageColumns+` FROM pages p
		WHERE p.parent_id=$1 AND p.kind='shared' ORDER BY lower(p.title), p.slug`, parentID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPage)
}

// PageAncestors returns the path from the community root to the immediate parent.
func (s *Store) PageAncestors(ctx context.Context, page Page) ([]Page, error) {
	if !page.IsSubpage() {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE ancestors(id, parent_id, depth) AS (
		SELECT id, parent_id, 1 FROM pages WHERE id=$1 AND kind='shared'
		UNION ALL
		SELECT p.id, p.parent_id, a.depth+1 FROM ancestors a JOIN pages p ON p.id=a.parent_id WHERE p.kind='shared'
	) SELECT `+pageColumns+` FROM ancestors a JOIN pages p ON p.id=a.id ORDER BY a.depth DESC`, page.ParentID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPage)
}

// CreateSubpage seeds an independent shared page. It inherits authority by
// reference to the root, not by copying members or granting a new admin role.
func (s *Store) CreateSubpage(ctx context.Context, parentID, adminID, name string, files map[string]string) (Page, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Page, error) {
		if err := lockCommunityNames(ctx, tx); err != nil {
			return Page{}, err
		}
		parent, err := reviewerPage(ctx, tx, parentID, adminID, pagePin)
		if err != nil {
			return Page{}, err
		}
		slug, err := freeSlug(ctx, tx, name)
		if err != nil {
			return Page{}, err
		}
		page, err := scanPage(tx.QueryRowContext(ctx, `INSERT INTO pages AS p (slug, title, kind, live_id, parent_id, community_id)
			VALUES ($1, $2, 'shared', gen_random_uuid(), $3, $4) RETURNING `+pageColumns, slug, name, parent.ID, parent.RootID()))
		if hasSQLState(err, "23505") {
			return Page{}, ErrConflict
		}
		if err != nil {
			return Page{}, err
		}
		return page, seedRevision(ctx, tx, page.ID, page.LiveID, files)
	})
}
