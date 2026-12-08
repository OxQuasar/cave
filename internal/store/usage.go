package store

import "context"

// AIUsage is the token count of one model call.
type AIUsage struct {
	Source, Model                        string
	Input, CacheRead, CacheWrite, Output int64
}

// ThreadUsage summarizes a chat: the newest call's context size, cached share
// and output, and running totals across every call.
type ThreadUsage struct {
	Calls, LastInput, LastCached, LastOutput, Input, Output int64
}

// RecordUsage logs one model call against the thread's owner.
func (s *Store) RecordUsage(ctx context.Context, threadID, userID string, u AIUsage) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO ai_usage (user_id, thread_id, source, model, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens)
		SELECT user_id, id, $3, $4, $5, $6, $7, $8 FROM threads WHERE id = $1 AND user_id = $2`,
		threadID, userID, u.Source, u.Model, u.Input, u.CacheRead, u.CacheWrite, u.Output)
	return changed(result, err, ErrNotFound)
}

// ThreadUsage requires the caller to check thread ownership.
func (s *Store) ThreadUsage(ctx context.Context, threadID string) (ThreadUsage, error) {
	var u ThreadUsage
	err := s.db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0),
		coalesce((array_agg(input_tokens ORDER BY id DESC))[1], 0), coalesce((array_agg(cache_read_tokens ORDER BY id DESC))[1], 0),
		coalesce((array_agg(output_tokens ORDER BY id DESC))[1], 0)
		FROM ai_usage WHERE thread_id = $1`, threadID).Scan(&u.Calls, &u.Input, &u.Output, &u.LastInput, &u.LastCached, &u.LastOutput)
	return u, lookupError(err)
}
