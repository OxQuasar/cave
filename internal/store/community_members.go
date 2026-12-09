package store

import (
	"context"
	"database/sql"
)

type CommunityMember struct {
	Profile
	Admin bool
}

// CommunityMembers returns public profiles only. Current admins appear even
// without an opt-in row and are listed once if they also opted in.
func (s *Store) CommunityMembers(ctx context.Context, pageID string, limit, offset int) ([]CommunityMember, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH roster AS (
			SELECT user_id, false AS admin FROM page_members WHERE page_id = $1
			UNION ALL
			SELECT user_id, true AS admin FROM page_admins WHERE page_id = $1
		)
		SELECT u.id::text, u.alias, u.about_me, bool_or(r.admin)
		FROM roster r JOIN users u ON u.id = r.user_id AND u.approved
		JOIN pages p ON p.id = $1 AND p.kind = 'shared' AND p.slug <> $2
		GROUP BY u.id ORDER BY lower(u.alias), u.id LIMIT $3 OFFSET $4`, pageID, ForumSlug, limit, offset)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (CommunityMember, error) {
		var m CommunityMember
		err := row.Scan(&m.ID, &m.Alias, &m.AboutMe, &m.Admin)
		return m, err
	})
}

func (s *Store) CommunityMembership(ctx context.Context, pageID, userID string) (joined, admin bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM page_members WHERE page_id = $1 AND user_id = $2),
		EXISTS (SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)`, pageID, userID).Scan(&joined, &admin)
	return joined, admin, lookupError(err)
}

func (s *Store) SetCommunityMembership(ctx context.Context, pageID, userID string, join bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// Serialize against soft deletion; only a live community and an approved
		// member can have their membership changed here.
		var ok int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM pages p
			JOIN users u ON u.id = $2 AND u.approved
			WHERE p.id = $1 AND p.kind = 'shared' AND p.slug <> $3 FOR SHARE OF p`, pageID, userID, ForumSlug).Scan(&ok); err != nil {
			return lookupError(err)
		}
		query := `DELETE FROM page_members WHERE page_id = $1 AND user_id = $2`
		if join {
			// Admins are already on the roster. Don't add a redundant opt-in.
			query = `INSERT INTO page_members (page_id, user_id) SELECT $1, $2
				WHERE NOT EXISTS (SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)
				ON CONFLICT DO NOTHING`
		}
		_, err := tx.ExecContext(ctx, query, pageID, userID)
		return err
	})
}
