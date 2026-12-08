package store

import (
	"context"
	"time"
)

// RememberedDeepSeekVersion returns a non-secret selection ID, empty when no
// key is saved. UI and provider selection don't need the encrypted key itself.
func (s *Store) RememberedDeepSeekVersion(ctx context.Context, userID string) (string, error) {
	var version string
	err := s.db.QueryRowContext(ctx, `SELECT version::text FROM remembered_deepseek_keys WHERE user_id = $1`, userID).Scan(&version)
	if err = lookupError(err); err == ErrNotFound {
		err = nil
	}
	return version, err
}

// RememberedDeepSeekKey returns ciphertext for the selected version only
// while the initiating session still belongs to this approved member.
func (s *Store) RememberedDeepSeekKey(ctx context.Context, userID, version string, sessionHash []byte, now time.Time) ([]byte, error) {
	var ciphertext []byte
	err := s.db.QueryRowContext(ctx, `SELECT k.ciphertext FROM remembered_deepseek_keys k
		JOIN sessions s ON s.user_id = k.user_id JOIN users u ON u.id = k.user_id
		WHERE k.user_id = $1 AND k.version = $2 AND s.session_hash = $3 AND s.expires_at > $4 AND u.approved`,
		userID, version, sessionHash, now.UTC()).Scan(&ciphertext)
	return ciphertext, lookupError(err)
}

func (s *Store) SetRememberedDeepSeekKey(ctx context.Context, userID string, ciphertext []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO remembered_deepseek_keys (user_id, ciphertext) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, version = EXCLUDED.version`, userID, ciphertext)
	return lookupError(err)
}

func (s *Store) RemoveRememberedDeepSeekKey(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM remembered_deepseek_keys WHERE user_id = $1`, userID)
	return lookupError(err)
}
