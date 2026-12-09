package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrAdminChangesPaused = errors.New("admin changes are paused during community deletion")

func activeDeletion(ctx context.Context, tx *sql.Tx, pageID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM page_deletions
		WHERE page_id = $1 AND status IN ('voting', 'open'))`, pageID).Scan(&active)
	return active, err
}

// SetCommunityAdmin grants the role only to a member who joined this page.
// Removing an admin preserves their roster entry and cannot remove the founder.
func (s *Store) SetCommunityAdmin(ctx context.Context, pageID, actorID, targetID string, grant bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// Serialize with role changes, membership writes, publication and deletion.
		p, err := reviewerPage(ctx, tx, pageID, actorID, pagePublish)
		if err != nil {
			return err
		}
		if !p.HasProjectBoard() {
			return ErrNotFound
		}
		var allowed bool
		if err := tx.QueryRowContext(ctx, `SELECT $1::uuid <> $2::uuid AND ($4 OR NULLIF($3, '')::uuid IS DISTINCT FROM $2::uuid)`,
			actorID, targetID, p.CreatorID, grant).Scan(&allowed); err != nil {
			return lookupError(err)
		}
		if !allowed {
			return ErrForbidden
		}
		if active, err := activeDeletion(ctx, tx, pageID); err != nil {
			return err
		} else if active {
			return ErrAdminChangesPaused
		}
		if grant {
			result, err := tx.ExecContext(ctx, `INSERT INTO page_admins (page_id, user_id)
				SELECT m.page_id, m.user_id FROM page_members m JOIN users u ON u.id = m.user_id AND u.approved
				WHERE m.page_id = $1 AND m.user_id = $2 ON CONFLICT DO NOTHING`, pageID, targetID)
			return changed(result, err, ErrConflict)
		}
		// Keep an admin who was listed by role alone on the roster. They can
		// choose to leave after removal, like any other community member.
		result, err := tx.ExecContext(ctx, `DELETE FROM page_admins WHERE page_id = $1 AND user_id = $2`, pageID, targetID)
		if err := changed(result, err, ErrConflict); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO page_members (page_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, pageID, targetID)
		return err
	})
}
