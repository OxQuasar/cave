package store

import "context"

// ChatContext is private model state. SummarizedThrough is a message ID in the
// thread; the original rows still exist for the visible transcript.
type ChatContext struct {
	Summary                  string
	SummarizedThrough, Input int64
}

func (s *Store) ChatContext(ctx context.Context, threadID, userID string) (ChatContext, error) {
	var state ChatContext
	err := s.db.QueryRowContext(ctx, `SELECT context_summary, summarized_through, context_input
		FROM threads WHERE id=$1 AND user_id=$2 AND NOT deleted`, threadID, userID).
		Scan(&state.Summary, &state.SummarizedThrough, &state.Input)
	return state, lookupError(err)
}

// ContextMessages reads a bounded prefix of uncompacted messages in order.
// The caller holds the thread lock and has checked its owner.
func (s *Store) ContextMessages(ctx context.Context, threadID string, after int64, limit, maxBytes int) (messages []Message, more bool, err error) {
	rows, err := s.db.QueryContext(ctx, `WITH candidates AS (
		SELECT id, role, content FROM messages WHERE thread_id=$1 AND id>$2 ORDER BY id LIMIT ($3::int+1)
	), sized AS (
		SELECT *, sum(octet_length(content)+16) OVER (ORDER BY id) AS bytes,
			row_number() OVER (ORDER BY id) AS idx, count(*) OVER () AS total FROM candidates
	)
	SELECT id, role, content, idx < total FROM sized
	WHERE (idx <= $3 AND bytes <= $4) OR idx=1 ORDER BY id`, threadID, after, limit, maxBytes)
	if err != nil {
		return nil, false, lookupError(err)
	}
	messages, err = collect(rows, func(row scanner) (Message, error) {
		var m Message
		err := row.Scan(&m.ID, &m.Role, &m.Content, &more)
		return m, err
	})
	return messages, more, lookupError(err)
}

// SetChatSummary atomically installs a summary and its covered range. No
// transcript row is changed. The compare-and-swap rejects an obsolete result.
func (s *Store) SetChatSummary(ctx context.Context, threadID, userID string, before, through int64, summary string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE threads SET context_summary=$5,
		summarized_through=$4, context_input=0 WHERE id=$1 AND user_id=$2 AND NOT deleted AND summarized_through=$3
		AND $4>$3 AND EXISTS (SELECT 1 FROM messages WHERE thread_id=$1 AND id=$4)`,
		threadID, userID, before, through, summary)
	return changed(result, err, ErrConflict)
}

// RecordContextInput stores the last ordinary run's peak input for
// the next preflight. A summary call must not set this estimate.
func (s *Store) RecordContextInput(ctx context.Context, threadID, userID string, through, tokens int64) error {
	result, err := s.db.ExecContext(ctx, `UPDATE threads SET context_input=$4
		WHERE id=$1 AND user_id=$2 AND NOT deleted AND summarized_through=$3`, threadID, userID, through, tokens)
	return changed(result, err, ErrConflict)
}
