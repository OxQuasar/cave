package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"
)

const threadColumns = `id::text, user_id::text, page_id::text, created_at`

func scanThread(row scanner) (Thread, error) {
	var t Thread
	err := row.Scan(&t.ID, &t.UserID, &t.PageID, &t.CreatedAt)
	return t, lookupError(err)
}

func (s *Store) NewThread(ctx context.Context, pageID, userID string) (Thread, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Thread, error) {
		if _, err := participantPage(ctx, tx, pageID, userID, pagePin); err != nil {
			return Thread{}, err
		}
		return scanThread(tx.QueryRowContext(ctx, `INSERT INTO threads (page_id, user_id) VALUES ($1,$2) RETURNING `+threadColumns, pageID, userID))
	})
}

// DefaultThread returns the newest remaining chat or initializes the first
// chat. Once a member deletes their last chat, only NewThread starts another.
func (s *Store) DefaultThread(ctx context.Context, pageID, userID string) (Thread, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Thread, error) {
		if _, err := participantPage(ctx, tx, pageID, userID, pagePin); err != nil {
			return Thread{}, err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('cave:default-chat:' || $1::text || ':' || $2::text, 0))`, pageID, userID); err != nil {
			return Thread{}, err
		}
		t, err := scanThread(tx.QueryRowContext(ctx, `SELECT `+threadColumns+` FROM threads WHERE page_id = $1 AND user_id = $2 AND NOT deleted ORDER BY created_at DESC, id LIMIT 1`, pageID, userID))
		if !errors.Is(err, ErrNotFound) {
			return t, err
		}
		var started bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM threads WHERE page_id = $1 AND user_id = $2)`, pageID, userID).Scan(&started); err != nil || started {
			return Thread{}, err
		}
		return scanThread(tx.QueryRowContext(ctx, `INSERT INTO threads (page_id, user_id) VALUES ($1,$2) RETURNING `+threadColumns, pageID, userID))
	})
}

func (s *Store) Threads(ctx context.Context, pageID, userID string) ([]Thread, error) {
	if _, err := participantPage(ctx, s.db, pageID, userID, pageRead); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadColumns+` FROM threads WHERE page_id = $1 AND user_id = $2 AND NOT deleted ORDER BY created_at DESC, id`, pageID, userID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanThread)
}

func (s *Store) Thread(ctx context.Context, id, userID string) (Thread, error) {
	return scanThread(s.db.QueryRowContext(ctx, `SELECT `+threadColumns+` FROM threads t
		WHERE t.id=$1 AND t.user_id=$2 AND NOT t.deleted AND EXISTS (
			SELECT 1 FROM pages p JOIN users u ON u.id=t.user_id WHERE p.id=t.page_id AND NOT u.suspended AND `+draftPageOwnership+`)`, id, userID))
}

// DeleteThread removes private content while retaining the key for billed usage.
func (s *Store) DeleteThread(ctx context.Context, pageID, threadID, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := participantPage(ctx, tx, pageID, userID, pagePin); err != nil {
			return err
		}
		var locked bool
		err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('cave:thread:' || id::text, 0))
			FROM threads WHERE id=$1 AND page_id=$2 AND user_id=$3 AND NOT deleted`, threadID, pageID, userID).Scan(&locked)
		if err != nil {
			return lookupError(err)
		}
		if !locked {
			return ErrConflict
		}
		result, err := tx.ExecContext(ctx, `UPDATE threads SET deleted=true, context_summary='', summarized_through=0, context_input=0
			WHERE id=$1 AND page_id=$2 AND user_id=$3 AND NOT deleted`, threadID, pageID, userID)
		if err := changed(result, err, ErrNotFound); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM messages WHERE thread_id=$1`, threadID)
		return err
	})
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
		SELECT hashtextextended('cave:thread:' || t.id::text, 0) AS key
		FROM threads t JOIN pages p ON p.id=t.page_id JOIN users u ON u.id=t.user_id
		WHERE t.id=$1 AND t.user_id=$2 AND NOT t.deleted AND NOT u.suspended AND `+draftPageOwnership+`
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
	result, err := s.db.ExecContext(ctx, `INSERT INTO messages (thread_id, role, content)
		SELECT id, $2, $3 FROM threads WHERE id=$1 AND NOT deleted FOR SHARE`, threadID, role, content)
	return changed(result, err, ErrNotFound)
}
