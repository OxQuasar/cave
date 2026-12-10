package store

import (
	"context"
	"database/sql"
)

// reviewCommunityMembership pins the page and checks that the actor can manage
// membership. Root admin is not a substitute for this community's admin role.
func reviewCommunityMembership(ctx context.Context, tx *sql.Tx, pageID, adminID, lock string) error {
	p, err := reviewerPage(ctx, tx, pageID, adminID, lock)
	if err == nil && !p.HasProjectBoard() {
		return ErrNotFound
	}
	return err
}

func (s *Store) SetCommunityOpenJoin(ctx context.Context, pageID, adminID string, open bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := reviewCommunityMembership(ctx, tx, pageID, adminID, pagePublish); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE pages SET open_join = $2 WHERE id = $1`, pageID, open)
		return err
	})
}

// Only approved, active nonmembers without a pending invite can be invited.
// $1 is the locked page, and u is the candidate user in the outer statement.
const communityInviteEligible = `u.approved AND NOT u.suspended
	AND NOT EXISTS (SELECT 1 FROM page_members m WHERE m.page_id = $1 AND m.user_id = u.id)
	AND NOT EXISTS (SELECT 1 FROM page_admins a WHERE a.page_id = $1 AND a.user_id = u.id)
	AND NOT EXISTS (SELECT 1 FROM notifications n WHERE n.user_id = u.id AND n.community_id = $1
		AND n.kind = 'community-invite' AND n.response IS NULL)`

func (s *Store) SearchCommunityInvitees(ctx context.Context, pageID, adminID, query string) ([]Profile, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) ([]Profile, error) {
		if err := reviewCommunityMembership(ctx, tx, pageID, adminID, pagePin); err != nil || query == "" {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT u.id::text, `+displayAliasSQL+` FROM users u
			WHERE `+communityInviteEligible+` AND strpos(lower(`+displayAliasSQL+`), lower($2)) > 0
			ORDER BY (lower(`+displayAliasSQL+`) = lower($2)) DESC, lower(`+displayAliasSQL+`), u.id LIMIT 16`, pageID, query)
		if err != nil {
			return nil, lookupError(err)
		}
		return collect(rows, func(row scanner) (Profile, error) {
			var p Profile
			return p, row.Scan(&p.ID, &p.Alias)
		})
	})
}

// InviteCommunityMember creates the private notification, which is also the
// invitation record. Lock the page exclusively so membership cannot change
// between checking eligibility and inserting the invite.
func (s *Store) InviteCommunityMember(ctx context.Context, pageID, adminID, targetID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := reviewCommunityMembership(ctx, tx, pageID, adminID, pagePublish); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO notifications (community_id, actor_id, user_id, kind)
			SELECT $1, $2, u.id, 'community-invite' FROM users u WHERE u.id = $3 AND `+communityInviteEligible+`
			ON CONFLICT DO NOTHING`, pageID, adminID, targetID)
		return changed(result, err, ErrConflict)
	})
}

// AnswerCommunityInvite records one decision. Only its recipient can answer;
// acceptance adds regular membership in the same transaction.
func (s *Store) AnswerCommunityInvite(ctx context.Context, notificationID int64, userID string, accept bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var pageID string
		err := tx.QueryRowContext(ctx, `SELECT community_id::text FROM notifications
			WHERE id = $1 AND user_id = $2 AND kind = 'community-invite'`, notificationID, userID).Scan(&pageID)
		if err != nil {
			return lookupError(err)
		}
		if _, err := lockCommunity(ctx, tx, pageID, userID); err != nil {
			return err
		}
		response := "declined"
		if accept {
			response = "accepted"
		}
		result, err := tx.ExecContext(ctx, `UPDATE notifications SET response = $3
			WHERE id = $1 AND user_id = $2 AND response IS NULL`, notificationID, userID, response)
		if err := changed(result, err, ErrConflict); err != nil || !accept {
			return err
		}
		return joinCommunity(ctx, tx, pageID, userID)
	})
}
