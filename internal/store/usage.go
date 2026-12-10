package store

import "context"

// AIUsage is the token count of one model call.
type AIUsage struct {
	Source, Model                        string
	Input, CacheRead, CacheWrite, Output int64
	RunNew                               *int64 // Cumulative input not read from cache during this send.
}

// ThreadUsage includes the latest call, its send's cumulative fresh input,
// and accounting totals across the whole thread.
type ThreadUsage struct {
	Calls, LastInput, LastCached, Input, Output int64
	LastRunNew                                  *int64 // nil if the latest call predates per-send metering.
	TranscriptBytes                             int64  // UTF-8 bytes in all saved user and assistant message text.
}

// RecordUsage logs one model call against the thread's owner.
func (s *Store) RecordUsage(ctx context.Context, threadID, userID string, u AIUsage) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO ai_usage (user_id, thread_id, source, model, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, run_new_tokens)
		SELECT user_id, id, $3, $4, $5, $6, $7, $8, $9 FROM threads WHERE id = $1 AND user_id = $2`,
		threadID, userID, u.Source, u.Model, u.Input, u.CacheRead, u.CacheWrite, u.Output, u.RunNew)
	return changed(result, err, ErrNotFound)
}

// ThreadUsage requires the caller to check thread ownership.
func (s *Store) ThreadUsage(ctx context.Context, threadID string) (ThreadUsage, error) {
	var u ThreadUsage
	err := s.db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0),
		coalesce((array_agg(input_tokens ORDER BY id DESC))[1], 0), coalesce((array_agg(cache_read_tokens ORDER BY id DESC))[1], 0),
		(array_agg(run_new_tokens ORDER BY id DESC))[1],
		(SELECT coalesce(sum(octet_length(content)), 0) FROM messages WHERE thread_id = $1 AND role IN ('user', 'assistant'))
		FROM ai_usage WHERE thread_id = $1`, threadID).Scan(&u.Calls, &u.Input, &u.Output, &u.LastInput, &u.LastCached, &u.LastRunNew, &u.TranscriptBytes)
	return u, lookupError(err)
}
