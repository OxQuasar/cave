package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

const DirectMessageRate = 20

var ErrDirectMessageRate = errors.New("direct message send limit reached")

// IDs are strings on the wire so JavaScript can round-trip bigint cursors.
type DirectMessage struct {
	ID     string    `json:"id"`
	Body   string    `json:"body"`
	Mine   bool      `json:"mine"`
	Unread bool      `json:"unread"`
	SentAt time.Time `json:"sent_at"`
}

type MessagePeer struct {
	ID     string `json:"id"`
	Alias  string `json:"alias"`
	Unread int    `json:"unread"`
}

const displayAliasSQL = `COALESCE(NULLIF(u.alias, ''), 'member-' || left(u.id::text, 12))`

func scanPeer(row scanner) (MessagePeer, error) {
	var p MessagePeer
	err := row.Scan(&p.ID, &p.Alias, &p.Unread)
	return p, lookupError(err)
}

// SearchMessagePeers exposes only public identifiers and aliases to members.
func (s *Store) SearchMessagePeers(ctx context.Context, viewerID, query string) ([]MessagePeer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id::text, `+displayAliasSQL+` AS name, 0 FROM users u
		WHERE u.approved AND NOT u.suspended AND u.id <> $1 AND strpos(lower(`+displayAliasSQL+`), lower($2)) > 0
		ORDER BY (lower(`+displayAliasSQL+`) = lower($2)) DESC, lower(`+displayAliasSQL+`), u.id LIMIT 16`, viewerID, query)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPeer)
}

func (s *Store) MessageInbox(ctx context.Context, userID string) ([]MessagePeer, error) {
	rows, err := s.db.QueryContext(ctx, `WITH activity AS (
		SELECT recipient_id AS peer, id, false AS unread FROM direct_messages WHERE sender_id = $1
		UNION ALL
		SELECT sender_id AS peer, id, read_at IS NULL FROM direct_messages WHERE recipient_id = $1
	)
	SELECT u.id::text, `+displayAliasSQL+`, count(*) FILTER (WHERE a.unread)
	FROM activity a JOIN users u ON u.id = a.peer AND u.approved
	GROUP BY u.id ORDER BY bool_or(a.unread) DESC, max(a.id) DESC LIMIT 50`, userID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPeer)
}

func (s *Store) UnreadDirectMessages(ctx context.Context, userID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM direct_messages m
		JOIN users u ON u.id = m.sender_id AND u.approved WHERE m.recipient_id = $1 AND m.read_at IS NULL`, userID).Scan(&count)
	return count, lookupError(err)
}

const DirectMessagePageSize = 40

func (s *Store) DirectMessages(ctx context.Context, userID, peerID string, before int64) ([]DirectMessage, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id::text, body, sender_id = $1, (recipient_id = $1 AND read_at IS NULL), created_at FROM direct_messages
		WHERE ((sender_id = $1 AND recipient_id = $2) OR (sender_id = $2 AND recipient_id = $1))
		AND ($3::bigint = 0 OR id < $3) ORDER BY id DESC LIMIT $4`, userID, peerID, before, DirectMessagePageSize+1)
	if err != nil {
		return nil, false, lookupError(err)
	}
	messages, err := collect(rows, func(row scanner) (DirectMessage, error) {
		var m DirectMessage
		err := row.Scan(&m.ID, &m.Body, &m.Mine, &m.Unread, &m.SentAt)
		m.SentAt = m.SentAt.UTC()
		return m, err
	})
	more := len(messages) > DirectMessagePageSize
	if more {
		messages = messages[:DirectMessagePageSize]
	}
	slices.Reverse(messages)
	return messages, more, err
}

func (s *Store) SendDirectMessage(ctx context.Context, userID, peerID, body string) error {
	if userID == peerID {
		return ErrNotFound
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		// Serialize this sender's quota checks without blocking another sender's FK check.
		var allowed bool
		if err := tx.QueryRowContext(ctx, `SELECT approved AND NOT suspended FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID).Scan(&allowed); err != nil {
			return lookupError(err)
		}
		if !allowed {
			return ErrForbidden
		}
		var recent int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM direct_messages
			WHERE sender_id = $1 AND created_at > clock_timestamp() - interval '1 minute'`, userID).Scan(&recent); err != nil {
			return err
		}
		if recent >= DirectMessageRate {
			return ErrDirectMessageRate
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO direct_messages (sender_id, recipient_id, body)
			SELECT $1, id, $3 FROM users WHERE id = $2 AND approved AND NOT suspended`, userID, peerID, body)
		return changed(result, err, ErrNotFound)
	})
}

func (s *Store) ReadDirectMessages(ctx context.Context, readerID, peerID string, ids []int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE direct_messages SET read_at = clock_timestamp()
		WHERE recipient_id = $1 AND sender_id = $2 AND read_at IS NULL AND id = ANY($3::bigint[])`, readerID, peerID, ids)
	return lookupError(err)
}
