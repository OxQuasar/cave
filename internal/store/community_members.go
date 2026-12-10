package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrInviteOnly = errors.New("community membership is by invitation only")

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

// lockCommunity pins the membership policy against changes and soft deletion.
func lockCommunity(ctx context.Context, tx *sql.Tx, pageID, userID string) (openJoin bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT p.open_join FROM pages p
		WHERE p.id = $1 AND p.kind = 'shared' AND p.slug <> $2 FOR SHARE OF p`, pageID, ForumSlug).Scan(&openJoin)
	if err != nil {
		return false, lookupError(err)
	}
	var active int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id = $1 AND approved AND NOT suspended FOR SHARE`, userID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrForbidden
	}
	return openJoin, lookupError(err)
}

func (s *Store) SetCommunityMembership(ctx context.Context, pageID, userID string, join bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		openJoin, err := lockCommunity(ctx, tx, pageID, userID)
		if err != nil {
			return err
		}
		if !join {
			_, err := tx.ExecContext(ctx, `DELETE FROM page_members WHERE page_id = $1 AND user_id = $2`, pageID, userID)
			return err
		}
		if !openJoin {
			return ErrInviteOnly
		}
		// Joining via the public roster fulfills a pending invitation too.
		// Like accepting an invite, lock its notification before the roster row.
		if _, err := tx.ExecContext(ctx, `UPDATE notifications SET response = 'accepted'
			WHERE user_id = $2 AND community_id = $1 AND kind = 'community-invite' AND response IS NULL`, pageID, userID); err != nil {
			return err
		}
		return joinCommunity(ctx, tx, pageID, userID)
	})
}

func joinCommunity(ctx context.Context, tx *sql.Tx, pageID, userID string) error {
	// Admins are already on the roster. Don't add a redundant opt-in.
	_, err := tx.ExecContext(ctx, `INSERT INTO page_members (page_id, user_id) SELECT $1, $2
		WHERE NOT EXISTS (SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)
		ON CONFLICT DO NOTHING`, pageID, userID)
	return err
}
