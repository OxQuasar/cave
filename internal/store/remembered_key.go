package store

import (
	"context"
	"database/sql"
	"time"
)

type RememberedCredentialInfo struct {
	Kind, Version string
	ExpiresAt     time.Time // Zero for API keys.
}

// RememberedCredential reads the information needed to display settings and
// select a provider, but not the secret itself. No row returns a zero value.
func (s *Store) RememberedCredential(ctx context.Context, userID string) (RememberedCredentialInfo, error) {
	var info RememberedCredentialInfo
	var expiry sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT kind, version::text, expires_at FROM remembered_ai_credentials WHERE user_id = $1`, userID).
		Scan(&info.Kind, &info.Version, &expiry)
	if err = lookupError(err); err == ErrNotFound {
		err = nil
	}
	info.ExpiresAt = expiry.Time.UTC()
	return info, err
}

// RememberedCiphertext returns the unexpired selected credential only while
// the initiating session still belongs to this approved member.
func (s *Store) RememberedCiphertext(ctx context.Context, userID, version string, sessionHash []byte, now time.Time) (kind string, ciphertext []byte, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT k.kind, k.ciphertext FROM remembered_ai_credentials k
		JOIN sessions s ON s.user_id = k.user_id JOIN users u ON u.id = k.user_id
		WHERE k.user_id = $1 AND k.version = $2 AND s.session_hash = $3 AND s.expires_at > $4 AND u.approved
		AND (k.expires_at IS NULL OR k.expires_at > $4)`,
		userID, version, sessionHash, now.UTC()).Scan(&kind, &ciphertext)
	return kind, ciphertext, lookupError(err)
}

func (s *Store) SetRememberedCredential(ctx context.Context, userID, kind string, expiresAt time.Time, ciphertext []byte) error {
	var expiry any
	if !expiresAt.IsZero() {
		expiry = expiresAt.UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO remembered_ai_credentials (user_id, kind, expires_at, ciphertext) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id) DO UPDATE SET kind = EXCLUDED.kind, expires_at = EXCLUDED.expires_at,
		ciphertext = EXCLUDED.ciphertext, version = EXCLUDED.version`, userID, kind, expiry, ciphertext)
	return lookupError(err)
}

// RemoveRememberedCredential checks the displayed version for explicit
// removal. An empty version is only for a new session-only replacement.
func (s *Store) RemoveRememberedCredential(ctx context.Context, userID, kind, version string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM remembered_ai_credentials
		WHERE user_id = $1 AND kind = $2 AND ($3 = '' OR version::text = $3)`, userID, kind, version)
	if version == "" {
		return lookupError(err)
	}
	return changed(result, err, ErrConflict)
}
