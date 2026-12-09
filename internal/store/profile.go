package store

import "context"

// PublicProfile does not select account credentials, private application text,
// or page data. Only admitted members have a public profile.
func (s *Store) PublicProfile(ctx context.Context, userID string) (Profile, error) {
	var p Profile
	err := s.db.QueryRowContext(ctx, `SELECT id::text, alias, about_me FROM users WHERE id = $1 AND approved`, userID).Scan(&p.ID, &p.Alias, &p.AboutMe)
	return p, lookupError(err)
}

type DirectoryProfile struct {
	Profile
	EmailAvailable bool
}

func (s *Store) DirectoryProfiles(ctx context.Context, limit, offset int) ([]DirectoryProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id::text, alias, about_me, share_email AND NOT suspended FROM users WHERE approved
		ORDER BY lower(COALESCE(NULLIF(alias, ''), 'member-' || left(id::text, 12))), id LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (DirectoryProfile, error) {
		var p DirectoryProfile
		err := row.Scan(&p.ID, &p.Alias, &p.AboutMe, &p.EmailAvailable)
		return p, err
	})
}

// MemberEmail checks the current preference and stays separate from public profile queries.
func (s *Store) MemberEmail(ctx context.Context, userID string) (string, error) {
	var email string
	err := s.db.QueryRowContext(ctx, `SELECT email FROM users WHERE id = $1 AND approved AND NOT suspended AND share_email`, userID).Scan(&email)
	return email, lookupError(err)
}

func (s *Store) SetProfile(ctx context.Context, userID, alias, aboutMe string, shareEmail bool) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET alias = $2, about_me = $3, share_email = $4
		WHERE id = $1 AND approved AND NOT suspended`, userID, alias, aboutMe, shareEmail)
	return changed(result, err, ErrNotFound)
}
