package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// DeletionWeek is how long members have to step up as admins once every admin
// of a community agreed to delete it.
const DeletionWeek = 7 * 24 * time.Hour

// Notification kinds. Each deletion notice renders the deletion's current state.
const (
	NoticeDeletionProposed = "deletion-proposed" // To the other admins: agree or reject.
	NoticeDeletionRejected = "deletion-rejected" // To the other admins.
	NoticeDeletionOpen     = "deletion-open"     // To every member: step up as admin.
	NoticeDeletionRescued  = "deletion-rescued"  // To each member who stepped up: now an admin.
	NoticeDeletionHandover = "deletion-handover" // To each earlier admin: stay on or step down.
	NoticeDeletionDeleted  = "deletion-deleted"  // To the admins of a deleted community.
)

// Deletion is a community deletion as one viewer sees it. Status is voting,
// open, rejected, rescued or deleted.
type Deletion struct {
	ID, PageID, Slug, Title, Status        string
	Proposer                               Profile
	ClosesAt                               time.Time // Set once every admin agreed.
	Agreed, Admins, Volunteers             int
	Admin, Member, AgreedByMe, Volunteered bool // The viewer's standing.
}

// CanVolunteer reports whether the viewer may step up as admin, or withdraw.
func (d Deletion) CanVolunteer() bool { return d.Status == "open" && d.Member && !d.Admin }

// Notification is one notice to a member; Response records their decision, if any.
type Notification struct {
	ID        int64
	Kind      string
	Actor     Profile
	Response  string
	CreatedAt time.Time
	Unread    bool
	Deletion  Deletion
	Community Page // Set for invitations; only slug, title and kind are needed.
}

// $1 is the viewer's user ID, or "" for a signed-out visitor.
const deletionSelect = `SELECT d.id::text, d.page_id::text, coalesce(p.public_slug, p.slug), p.title, d.status, pu.id::text, pu.alias, d.closes_at,
	(SELECT count(*) FROM deletion_agreements g JOIN page_admins a ON a.page_id = d.page_id AND a.user_id = g.user_id WHERE g.deletion_id = d.id),
	(SELECT count(*) FROM page_admins a WHERE a.page_id = d.page_id),
	(SELECT count(*) FROM deletion_volunteers x WHERE x.deletion_id = d.id),
	EXISTS(SELECT 1 FROM page_admins a WHERE a.page_id = d.page_id AND a.user_id = me.id),
	coalesce(me.approved, false),
	EXISTS(SELECT 1 FROM deletion_agreements g WHERE g.deletion_id = d.id AND g.user_id = me.id),
	EXISTS(SELECT 1 FROM deletion_volunteers x WHERE x.deletion_id = d.id AND x.user_id = me.id)
	FROM page_deletions d JOIN pages p ON p.id = d.page_id JOIN users pu ON pu.id = d.proposed_by
	LEFT JOIN users me ON me.id = nullif($1, '')::uuid`

func scanDeletion(row scanner) (Deletion, error) {
	var d Deletion
	var closes sql.NullTime
	err := row.Scan(&d.ID, &d.PageID, &d.Slug, &d.Title, &d.Status, &d.Proposer.ID, &d.Proposer.Alias, &closes,
		&d.Agreed, &d.Admins, &d.Volunteers, &d.Admin, &d.Member, &d.AgreedByMe, &d.Volunteered)
	d.ClosesAt = closes.Time.UTC()
	return d, lookupError(err)
}

// ActiveDeletion returns a community's deletion in voting or open, or ErrNotFound.
func (s *Store) ActiveDeletion(ctx context.Context, pageID, viewerID string) (Deletion, error) {
	return scanDeletion(s.db.QueryRowContext(ctx, deletionSelect+` WHERE d.page_id = $2 AND d.status IN ('voting', 'open')`, viewerID, pageID))
}

func (s *Store) GetDeletion(ctx context.Context, deletionID, viewerID string) (Deletion, error) {
	return scanDeletion(s.db.QueryRowContext(ctx, deletionSelect+` WHERE d.id = $2`, viewerID, deletionID))
}

// ProposeDeletion starts a deletion vote; the proposer's agreement counts.
func (s *Store) ProposeDeletion(ctx context.Context, pageID, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// Lock first: checks in the locking statement would read the snapshot
		// from before any wait for the lock.
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM pages WHERE id = $1 FOR UPDATE`, pageID); err != nil {
			return lookupError(err)
		}
		var deletable, admin, active bool
		err := tx.QueryRowContext(ctx, `SELECT p.kind = 'shared' AND p.parent_id IS NULL,
			EXISTS(SELECT 1 FROM page_admins a JOIN users u ON u.id = a.user_id WHERE a.page_id = p.id AND a.user_id = $2 AND u.approved),
			EXISTS(SELECT 1 FROM page_deletions d WHERE d.page_id = p.id AND d.status IN ('voting', 'open'))
			FROM pages p WHERE p.id = $1`, pageID, userID).Scan(&deletable, &admin, &active)
		if err != nil {
			return lookupError(err)
		}
		if !deletable || !admin {
			return ErrForbidden
		}
		if active {
			return ErrConflict
		}
		var id string
		if err := tx.QueryRowContext(ctx, `INSERT INTO page_deletions (page_id, proposed_by) VALUES ($1, $2) RETURNING id::text`, pageID, userID).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO deletion_agreements (deletion_id, user_id) VALUES ($1, $2)`, id, userID); err != nil {
			return err
		}
		if err := notifyAdmins(ctx, tx, pageID, userID, NoticeDeletionProposed, id); err != nil {
			return err
		}
		return openIfAgreed(ctx, tx, id)
	})
}

// DecideDeletion records an admin's vote. Agreement from every current admin
// opens the week for members; any rejection ends the deletion.
func (s *Store) DecideDeletion(ctx context.Context, deletionID, userID string, agree bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		pageID, status, _, err := lockDeletion(ctx, tx, deletionID)
		if err != nil {
			return err
		}
		admin, err := pageAdmin(ctx, tx, pageID, userID)
		if err != nil {
			return err
		}
		if !admin {
			return ErrForbidden
		}
		if status != "voting" {
			return ErrConflict
		}
		if !agree {
			if _, err := tx.ExecContext(ctx, `UPDATE page_deletions SET status = 'rejected', settled_at = now() WHERE id = $1`, deletionID); err != nil {
				return err
			}
			return notifyAdmins(ctx, tx, pageID, userID, NoticeDeletionRejected, deletionID)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO deletion_agreements (deletion_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, deletionID, userID); err != nil {
			return err
		}
		return openIfAgreed(ctx, tx, deletionID)
	})
}

// Volunteer steps a member up as a future admin during the open week, or
// withdraws them. Existing admins cannot step up.
func (s *Store) Volunteer(ctx context.Context, deletionID, userID string, stepUp bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		pageID, _, open, err := lockDeletion(ctx, tx, deletionID)
		if err != nil {
			return err
		}
		if !open {
			return ErrConflict
		}
		var member, admin bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = $2 AND approved),
			EXISTS(SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)`, pageID, userID).Scan(&member, &admin); err != nil {
			return lookupError(err)
		}
		if !member || admin {
			return ErrForbidden
		}
		statement := `DELETE FROM deletion_volunteers WHERE deletion_id = $1 AND user_id = $2`
		if stepUp {
			statement = `INSERT INTO deletion_volunteers (deletion_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`
		}
		_, err = tx.ExecContext(ctx, statement, deletionID, userID)
		return err
	})
}

// SettleDeletions closes every open deletion whose week ended by now. Members
// who stepped up become admins and the community stays; with no one, the page
// becomes kind 'deleted'. It returns how many deletions it settled; a failed
// deletion doesn't hold up the others.
func (s *Store) SettleDeletions(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id::text FROM page_deletions WHERE status = 'open' AND closes_at <= $1 ORDER BY closes_at`, now)
	if err != nil {
		return 0, err
	}
	ids, err := collect(rows, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	})
	if err != nil {
		return 0, err
	}
	settled, failed := 0, []error{}
	for _, id := range ids {
		err := s.write(ctx, func(tx *sql.Tx) error {
			pageID, status, _, err := lockDeletion(ctx, tx, id)
			if err != nil || status != "open" {
				return err
			}
			// Volunteers who are still members and not already admins.
			const volunteers = `SELECT v.user_id FROM deletion_volunteers v JOIN users u ON u.id = v.user_id AND u.approved
				WHERE v.deletion_id = $1 AND NOT EXISTS (SELECT 1 FROM page_admins a WHERE a.page_id = $2 AND a.user_id = v.user_id)`
			var rescued bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(`+volunteers+`)`, id, pageID).Scan(&rescued); err != nil {
				return err
			}
			outcome := "deleted"
			if rescued {
				outcome = "rescued"
				if err := notifyAdmins(ctx, tx, pageID, "", NoticeDeletionHandover, id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO notifications (user_id, kind, deletion_id)
					SELECT user_id, $3, $1 FROM (`+volunteers+`) v`, id, pageID, NoticeDeletionRescued); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO page_admins (page_id, user_id) SELECT $2, user_id FROM (`+volunteers+`) v`, id, pageID); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE pages SET kind = 'deleted', deleted_at = $2 WHERE id = $1 OR community_id = $1`, pageID, now); err != nil {
					return err
				}
				if err := notifyAdmins(ctx, tx, pageID, "", NoticeDeletionDeleted, id); err != nil {
					return err
				}
			}
			_, err = tx.ExecContext(ctx, `UPDATE page_deletions SET status = $2, settled_at = $3 WHERE id = $1`, id, outcome, now)
			return err
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("deletion %s: %w", id, err))
			continue
		}
		settled++
	}
	return settled, errors.Join(failed...)
}

// AnswerHandover records an earlier admin's choice after a rescue: stay on, or
// step down. The last admin of a community cannot step down.
func (s *Store) AnswerHandover(ctx context.Context, notificationID int64, userID string, stay bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var deletionID string
		if err := tx.QueryRowContext(ctx, `SELECT deletion_id::text FROM notifications WHERE id = $1 AND user_id = $2 AND kind = $3`,
			notificationID, userID, NoticeDeletionHandover).Scan(&deletionID); err != nil {
			return lookupError(err)
		}
		pageID, _, _, err := lockDeletion(ctx, tx, deletionID)
		if err != nil {
			return err
		}
		var answered bool
		if err := tx.QueryRowContext(ctx, `SELECT response IS NOT NULL FROM notifications WHERE id = $1 FOR UPDATE`, notificationID).Scan(&answered); err != nil {
			return err
		}
		if answered {
			return ErrConflict
		}
		response := "stay"
		if !stay {
			// An earlier handover must not drop a voter from a later deletion.
			if active, err := activeDeletion(ctx, tx, pageID); err != nil {
				return err
			} else if active {
				return ErrAdminChangesPaused
			}
			response = "leave"
			result, err := tx.ExecContext(ctx, `DELETE FROM page_admins WHERE page_id = $1 AND user_id = $2
				AND EXISTS (SELECT 1 FROM page_admins b WHERE b.page_id = $1 AND b.user_id <> $2)`, pageID, userID)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				admin, err := pageAdmin(ctx, tx, pageID, userID)
				if err != nil {
					return err
				}
				if admin {
					return ErrConflict // The last admin stays.
				}
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE notifications SET response = $2 WHERE id = $1`, notificationID, response)
		return err
	})
}

// ReadNotifications returns a member's newest notifications and marks them read.
func (s *Store) ReadNotifications(ctx context.Context, userID string) ([]Notification, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) ([]Notification, error) {
		type row struct {
			n          Notification
			deletionID string
		}
		// Always include open invitations, even after more than 50 newer notices.
		rows, err := tx.QueryContext(ctx, `WITH recent AS (
			SELECT id FROM notifications WHERE user_id = $1 OR user_id IS NULL ORDER BY id DESC LIMIT 50
		), pending AS (
			SELECT n.id FROM notifications n JOIN pages p ON p.id = n.community_id AND p.kind = 'shared'
			WHERE n.user_id = $1 AND n.kind = 'community-invite' AND n.response IS NULL
		), displayed AS (SELECT id FROM recent UNION SELECT id FROM pending)
		SELECT n.id, n.kind, coalesce(n.actor_id::text, ''), coalesce(ac.alias, ''), coalesce(n.response, ''),
			n.created_at, n.id > u.notifications_seen, coalesce(n.deletion_id::text, ''),
			coalesce(p.slug, ''), coalesce(p.public_slug, ''), coalesce(p.title, ''), coalesce(p.kind, '')
		FROM displayed d JOIN notifications n ON n.id = d.id JOIN users u ON u.id = $1 AND u.approved
		LEFT JOIN users ac ON ac.id = n.actor_id LEFT JOIN pages p ON p.id = n.community_id
		ORDER BY (n.id IN (SELECT id FROM pending)) DESC, n.id DESC`, userID)
		if err != nil {
			return nil, lookupError(err)
		}
		found, err := collect(rows, func(sc scanner) (row, error) {
			var r row
			err := sc.Scan(&r.n.ID, &r.n.Kind, &r.n.Actor.ID, &r.n.Actor.Alias, &r.n.Response, &r.n.CreatedAt, &r.n.Unread,
				&r.deletionID, &r.n.Community.Slug, &r.n.Community.PublicSlug, &r.n.Community.Title, &r.n.Community.Kind)
			r.n.CreatedAt = r.n.CreatedAt.UTC()
			return r, err
		})
		if err != nil {
			return nil, err
		}
		list := make([]Notification, len(found))
		for i, r := range found {
			list[i] = r.n
			if r.deletionID != "" {
				if list[i].Deletion, err = scanDeletion(tx.QueryRowContext(ctx, deletionSelect+` WHERE d.id = $2`, userID, r.deletionID)); err != nil {
					return nil, err
				}
			}
		}
		var latest int64
		for _, notice := range list {
			latest = max(latest, notice.ID)
		}
		if latest > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET notifications_seen = greatest(notifications_seen, $2) WHERE id = $1`, userID, latest); err != nil {
				return nil, err
			}
		}
		return list, nil
	})
}

type NotificationCounts struct {
	Unread, PendingEntries, PendingInvites int
}

// CountNotifications separates unread notices from invitations and entry
// requests, which stay in the badge until resolved.
func (s *Store) CountNotifications(ctx context.Context, userID string) (NotificationCounts, error) {
	var counts NotificationCounts
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM notifications n WHERE n.id > u.notifications_seen
			AND (n.user_id = u.id OR n.user_id IS NULL) AND n.kind <> 'community-invite'),
		CASE WHEN EXISTS (SELECT 1 FROM root_admin_emails r WHERE r.email = u.email)
			THEN (SELECT count(*) FROM entry_applications WHERE status = 'pending' AND mail_sent_at IS NULL)
			ELSE 0 END,
		(SELECT count(*) FROM notifications n JOIN pages p ON p.id = n.community_id AND p.kind = 'shared'
			WHERE n.user_id = u.id AND n.kind = 'community-invite' AND n.response IS NULL)
		FROM users u WHERE u.id = $1 AND u.approved AND NOT u.suspended`, userID).Scan(&counts.Unread, &counts.PendingEntries, &counts.PendingInvites)
	return counts, lookupError(err)
}

// lockDeletion locks the deletion's page, then the deletion. Every deletion
// change takes the page lock first, so votes, step-ups, handovers and the
// settler serialize per community. open means members may still step up.
func lockDeletion(ctx context.Context, tx *sql.Tx, deletionID string) (pageID, status string, open bool, err error) {
	if err = tx.QueryRowContext(ctx, `SELECT page_id::text FROM page_deletions WHERE id = $1`, deletionID).Scan(&pageID); err != nil {
		return "", "", false, lookupError(err)
	}
	if _, err = tx.ExecContext(ctx, `SELECT 1 FROM pages WHERE id = $1 FOR UPDATE`, pageID); err != nil {
		return "", "", false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT status, status = 'open' AND closes_at > now() FROM page_deletions WHERE id = $1 FOR UPDATE`, deletionID).Scan(&status, &open)
	return pageID, status, open, err
}

// openIfAgreed opens the member week once every current admin has agreed, and
// tells every member.
func openIfAgreed(ctx context.Context, tx *sql.Tx, deletionID string) error {
	var opened bool
	err := tx.QueryRowContext(ctx, `UPDATE page_deletions d SET status = 'open', closes_at = now() + make_interval(secs => $2)
		WHERE d.id = $1 AND d.status = 'voting' AND NOT EXISTS (SELECT 1 FROM page_admins a WHERE a.page_id = d.page_id
			AND NOT EXISTS (SELECT 1 FROM deletion_agreements g WHERE g.deletion_id = d.id AND g.user_id = a.user_id))
		RETURNING true`, deletionID, DeletionWeek.Seconds()).Scan(&opened)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO notifications (kind, deletion_id) VALUES ($1, $2)`, NoticeDeletionOpen, deletionID)
	return err
}

// notifyAdmins sends a notice to a community's admins, except the actor.
func notifyAdmins(ctx context.Context, tx *sql.Tx, pageID, actorID, kind, deletionID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO notifications (user_id, kind, actor_id, deletion_id)
		SELECT user_id, $3, nullif($2, '')::uuid, $4 FROM page_admins WHERE page_id = $1 AND user_id IS DISTINCT FROM nullif($2, '')::uuid`,
		pageID, actorID, kind, deletionID)
	return err
}

func pageAdmin(ctx context.Context, tx *sql.Tx, pageID, userID string) (bool, error) {
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM page_admins WHERE page_id = $1 AND user_id = $2)`, pageID, userID).Scan(&admin)
	return admin, lookupError(err)
}
