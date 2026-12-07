package store

import "context"

// PublicProfile does not select account credentials, private application text,
// or page data. Only admitted members have a public profile.
func (s *Store) PublicProfile(ctx context.Context, userID string) (Profile, error) {
	return scanProfile(s.db.QueryRowContext(ctx, `SELECT id::text, alias, about_me FROM users WHERE id = $1 AND approved`, userID))
}

func (s *Store) PublicProfiles(ctx context.Context, limit, offset int) ([]Profile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id::text, alias, about_me FROM users WHERE approved
		ORDER BY lower(COALESCE(NULLIF(alias, ''), 'member-' || left(id::text, 12))), id LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanProfile)
}

func scanProfile(row scanner) (Profile, error) {
	var p Profile
	err := row.Scan(&p.ID, &p.Alias, &p.AboutMe)
	return p, lookupError(err)
}

func (s *Store) SetProfile(ctx context.Context, userID, alias, aboutMe string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET alias = $2, about_me = $3 WHERE id = $1 AND approved`, userID, alias, aboutMe)
	return changed(result, err, ErrNotFound)
}
