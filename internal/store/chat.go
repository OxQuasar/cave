package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"
)

const threadColumns = `id::text, user_id::text, page_id::text`

func scanThread(row scanner) (Thread, error) {
	var t Thread
	err := row.Scan(&t.ID, &t.UserID, &t.PageID)
	return t, lookupError(err)
}

func (s *Store) NewThread(ctx context.Context, pageID, userID string) (Thread, error) {
	if _, err := participantPage(ctx, s.db, pageID, userID, pageRead); err != nil {
		return Thread{}, err
	}
	return scanThread(s.db.QueryRowContext(ctx, `INSERT INTO threads (page_id, user_id) VALUES ($1,$2) RETURNING `+threadColumns, pageID, userID))
}

// DefaultThread returns an existing chat or initializes the first chat. Lock
// the user/page pair and then recheck so two tabs cannot both initialize it.
func (s *Store) DefaultThread(ctx context.Context, pageID, userID string) (Thread, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Thread, error) {
		if _, err := participantPage(ctx, tx, pageID, userID, pageRead); err != nil {
			return Thread{}, err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('cave:default-chat:' || $1::text || ':' || $2::text, 0))`, pageID, userID); err != nil {
			return Thread{}, err
		}
		t, err := scanThread(tx.QueryRowContext(ctx, `SELECT `+threadColumns+` FROM threads WHERE page_id = $1 AND user_id = $2 ORDER BY created_at DESC, id LIMIT 1`, pageID, userID))
		if !errors.Is(err, ErrNotFound) {
			return t, err
		}
		return scanThread(tx.QueryRowContext(ctx, `INSERT INTO threads (page_id, user_id) VALUES ($1,$2) RETURNING `+threadColumns, pageID, userID))
	})
}

func (s *Store) Threads(ctx context.Context, pageID, userID string) ([]Thread, error) {
	if _, err := participantPage(ctx, s.db, pageID, userID, pageRead); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadColumns+` FROM threads WHERE page_id = $1 AND user_id = $2 ORDER BY created_at DESC, id`, pageID, userID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanThread)
}

func (s *Store) Thread(ctx context.Context, id, userID string) (Thread, error) {
	return scanThread(s.db.QueryRowContext(ctx, `SELECT `+threadColumns+` FROM threads WHERE id = $1 AND user_id = $2`, id, userID))
}

// HoldThread locks a PostgreSQL session without leaving a transaction open.
// Use the run context and defer the returned release. A bounded pool shared by
// the app's Store needs at least two connections; one is reserved for other work.
func (s *Store) HoldThread(ctx context.Context, threadID, userID string) (release func(), err error) {
	for {
		held := s.threadHolds.Load()
		if max := s.db.Stats().MaxOpenConnections; max > 0 && held >= int64(max-1) {
			return nil, ErrConflict
		}
		if s.threadHolds.CompareAndSwap(held, held+1) {
			break
		}
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		s.threadHolds.Add(-1)
		return nil, err
	}
	var key int64
	var acquired bool
	err = conn.QueryRowContext(ctx, `SELECT key, pg_try_advisory_lock(key) FROM (
		SELECT hashtextextended('cave:thread:' || id::text, 0) AS key FROM threads WHERE id = $1 AND user_id = $2
	) owned`, threadID, userID).Scan(&key, &acquired)
	if err != nil || !acquired {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			discardConnection(conn) // The lock result could have been lost.
		}
		_ = conn.Close()
		s.threadHolds.Add(-1)
		if err != nil {
			return nil, lookupError(err)
		}
		return nil, ErrConflict
	}
	var once sync.Once
	unlock := func() {
		once.Do(func() {
			defer s.threadHolds.Add(-1)
			defer conn.Close()
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var unlocked bool
			if err := conn.QueryRowContext(cleanup, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil || !unlocked {
				discardConnection(conn)
			}
		})
	}
	stop := context.AfterFunc(ctx, unlock)
	release = func() { stop(); unlock() }
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func discardConnection(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

// Messages and AppendMessage require the caller to check thread ownership.
func (s *Store) Messages(ctx context.Context, threadID string) ([]Message, error) {
	return s.RecentMessages(ctx, threadID, 200)
}

// RecentMessages returns the requested tail in chronological order. Ownership
// must be checked by the caller, just as with Messages.
func (s *Store) RecentMessages(ctx context.Context, threadID string, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT role, content FROM (
		SELECT id, role, content FROM messages WHERE thread_id = $1 ORDER BY id DESC LIMIT $2
	) recent ORDER BY id`, threadID, limit)
	if err != nil {
		return nil, lookupError(err)
	}
	messages, err := collect(rows, func(row scanner) (Message, error) {
		var m Message
		err := row.Scan(&m.Role, &m.Content)
		return m, err
	})
	return messages, lookupError(err)
}

func (s *Store) AppendMessage(ctx context.Context, threadID, role, content string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO messages (thread_id, role, content) VALUES ($1,$2,$3)`, threadID, role, content)
	if hasSQLState(err, "23503") {
		return ErrNotFound
	}
	return lookupError(err)
}
