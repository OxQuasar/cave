package store

import (
	"context"
	"time"
)

const presenceWindow = 2 * time.Minute

// RecordPresence updates only the authenticated browser session. Throttle
// writes so multiple tabs on that session don't each update the same row.
func (s *Store) RecordPresence(ctx context.Context, sessionHash []byte, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_visible_at = $2
		WHERE session_hash = $1 AND expires_at > $2
		AND (last_visible_at IS NULL OR last_visible_at <= $3)`, sessionHash, now.UTC(), now.UTC().Add(-20*time.Second))
	return err
}

func (s *Store) OnlineMembers(ctx context.Context, now time.Time) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT s.user_id)
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.last_visible_at > $1 AND s.expires_at > $2 AND u.approved AND NOT u.suspended`, now.UTC().Add(-presenceWindow), now.UTC()).Scan(&count)
	return count, err
}
