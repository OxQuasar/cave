package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrWebSearchLimit = errors.New("web search daily limit reached")

const (
	webSearchMemberDaily = 10
	webSearchSiteDaily   = 100
)

// ReserveWebSearch counts provider attempts, not results. Roll back the site
// reservation if the member's own allowance is exhausted.
func (s *Store) ReserveWebSearch(ctx context.Context, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, counter := range []struct {
			scope string
			cap   int
		}{{"site", webSearchSiteDaily}, {"member:" + userID, webSearchMemberDaily}} {
			result, err := tx.ExecContext(ctx, `INSERT INTO web_search_quota AS q (scope, utc_day, used)
				VALUES ($1, (now() AT TIME ZONE 'UTC')::date, 1)
				ON CONFLICT (scope) DO UPDATE SET utc_day = EXCLUDED.utc_day,
					used = CASE WHEN q.utc_day = EXCLUDED.utc_day THEN q.used + 1 ELSE 1 END
				WHERE q.utc_day < EXCLUDED.utc_day OR (q.utc_day = EXCLUDED.utc_day AND q.used < $2)`, counter.scope, counter.cap)
			if err := changed(result, err, ErrWebSearchLimit); err != nil {
				return err
			}
		}
		return nil
	})
}
