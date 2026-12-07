package store

import "context"

// PublicProfile does not select account credentials, private application text,
// or page data. Only admitted members have a public profile.
func (s *Store) PublicProfile(ctx context.Context, userID string) (Profile, error) {
	var p Profile
	err := s.db.QueryRowContext(ctx, `SELECT id::text, alias, about_me FROM users WHERE id = $1 AND approved`, userID).
		Scan(&p.ID, &p.Alias, &p.AboutMe)
	return p, lookupError(err)
}

func (s *Store) SetProfile(ctx context.Context, userID, alias, aboutMe string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET alias = $2, about_me = $3 WHERE id = $1 AND approved`, userID, alias, aboutMe)
	return changed(result, err, ErrNotFound)
}
