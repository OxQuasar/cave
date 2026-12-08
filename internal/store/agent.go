package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// One active pairing per personal page. Issuing a new code also revokes the
// previous connection. Store only digests of codes and access tokens.
func (s *Store) PairAgent(ctx context.Context, userID string, hash []byte) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO agent_connections (page_id, pair_hash, expires_at)
		SELECT id, $2, now() + interval '10 minutes' FROM pages WHERE owner_id = $1 AND kind = 'personal'
		ON CONFLICT (page_id) DO UPDATE SET pair_hash = EXCLUDED.pair_hash, token_hash = NULL, expires_at = EXCLUDED.expires_at`, userID, hash)
	return changed(result, err, ErrNotFound)
}

func (s *Store) ExchangeAgent(ctx context.Context, pair, token []byte) error {
	result, err := s.db.ExecContext(ctx, `UPDATE agent_connections SET pair_hash = NULL, token_hash = $2,
		expires_at = now() + interval '24 hours' WHERE pair_hash = $1 AND expires_at > now()`, pair, token)
	return changed(result, err, ErrForbidden)
}

func (s *Store) DisconnectAgent(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_connections c USING pages p
		WHERE p.id = c.page_id AND p.owner_id = $1 AND p.kind = 'personal'`, userID)
	return err
}

type AgentConnection struct {
	Paired    bool
	ExpiresAt time.Time
}

func (s *Store) AgentConnection(ctx context.Context, userID string) (AgentConnection, error) {
	var c AgentConnection
	err := s.db.QueryRowContext(ctx, `SELECT token_hash IS NOT NULL, expires_at FROM agent_connections c
		JOIN pages p ON p.id=c.page_id WHERE p.owner_id=$1 AND p.kind='personal' AND c.expires_at > now()`, userID).
		Scan(&c.Paired, &c.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	c.ExpiresAt = c.ExpiresAt.UTC()
	return c, err
}

// Lock the credential for the whole operation so revocation and writes are
// ordered. The page lock serializes agent and browser revisions.
func agentPage(ctx context.Context, tx *sql.Tx, token []byte) (Page, error) {
	var pageID, userID string
	err := tx.QueryRowContext(ctx, `SELECT p.id, p.owner_id FROM agent_connections c JOIN pages p ON p.id = c.page_id
		WHERE token_hash = $1 AND expires_at > now() AND p.kind = 'personal' FOR UPDATE OF c`, token).Scan(&pageID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return Page{}, ErrForbidden
	}
	if err != nil {
		return Page{}, err
	}
	return participantPage(ctx, tx, pageID, userID, pagePublish)
}

type AgentSnapshot struct {
	RevisionID string            `json:"revision_id"`
	Files      map[string]string `json:"files"`
	ImagePaths []string          `json:"image_paths,omitempty"`
}

func (s *Store) AgentMessage(ctx context.Context, token []byte, turnID, prompt string) (AgentSnapshot, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (AgentSnapshot, error) {
		p, err := agentPage(ctx, tx, token)
		if err != nil {
			return AgentSnapshot{}, err
		}
		d, err := agentDraft(ctx, tx, p)
		if err != nil {
			return AgentSnapshot{}, err
		}
		digest := sha256.Sum256([]byte(prompt))
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_events (page_id, turn_id, kind, revision_id, prompt_hash)
			VALUES ($1, $2, 'message', $3, $4) ON CONFLICT (page_id, turn_id, kind) DO NOTHING`, p.ID, turnID, d.HeadID, digest[:])
		if err != nil {
			return AgentSnapshot{}, err
		}
		var snapshot AgentSnapshot
		var data []byte
		err = tx.QueryRowContext(ctx, `SELECT e.revision_id, r.files FROM agent_events e
			JOIN revisions r ON r.id = e.revision_id WHERE e.page_id = $1 AND turn_id = $2 AND kind = 'message' AND prompt_hash = $3`,
			p.ID, turnID, digest[:]).Scan(&snapshot.RevisionID, &data)
		if errors.Is(err, sql.ErrNoRows) {
			return snapshot, ErrConflict
		}
		if err != nil {
			return snapshot, err
		}
		if err := json.Unmarshal(data, &snapshot.Files); err != nil {
			return snapshot, err
		}
		snapshot.ImagePaths, err = revisionImagePaths(ctx, tx, p.ID, snapshot.RevisionID)
		return snapshot, err
	})
}

// agentDraft is called under an exclusive page lock. Both editors use this head.
func agentDraft(ctx context.Context, tx *sql.Tx, p Page) (Draft, error) {
	d, err := scanDraft(tx.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts
		WHERE page_id=$1 AND user_id=$2 FOR UPDATE`, p.ID, p.OwnerID))
	if errors.Is(err, sql.ErrNoRows) {
		return Draft{PageID: p.ID, UserID: p.OwnerID, BaseID: p.LiveID, HeadID: p.LiveID}, nil
	}
	return d, err
}

// Rebase reads the latest draft head so the agent can reapply its own edits.
func (s *Store) RebaseAgentTurn(ctx context.Context, token []byte, turnID string) (AgentSnapshot, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (AgentSnapshot, error) {
		p, err := agentPage(ctx, tx, token)
		if err != nil {
			return AgentSnapshot{}, err
		}
		d, err := agentDraft(ctx, tx, p)
		if err != nil {
			return AgentSnapshot{}, err
		}
		var data []byte
		err = tx.QueryRowContext(ctx, `UPDATE agent_events m SET edit_base_id = r.id FROM revisions r
			WHERE m.page_id=$1 AND m.turn_id=$2 AND m.kind='message' AND r.page_id=$1 AND r.id=$3
			AND m.revision_id <> r.id AND (m.edit_base_id IS NULL OR m.edit_base_id=r.id)
			AND NOT EXISTS(SELECT 1 FROM agent_events e WHERE e.page_id=m.page_id AND e.turn_id=m.turn_id AND e.kind<>'message')
			RETURNING r.files`, p.ID, turnID, d.HeadID).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return AgentSnapshot{}, ErrConflict
		}
		if err != nil {
			return AgentSnapshot{}, err
		}
		snapshot := AgentSnapshot{RevisionID: d.HeadID}
		if err := json.Unmarshal(data, &snapshot.Files); err != nil {
			return snapshot, err
		}
		snapshot.ImagePaths, err = revisionImagePaths(ctx, tx, p.ID, snapshot.RevisionID)
		return snapshot, err
	})
}

// A turn stages changes only if its pinned revision is still the draft head.
// Only the authenticated browser's Apply action can publish a private draft.
func (s *Store) FinishAgentTurn(ctx context.Context, token []byte, turnID, base string, files map[string]string) (string, error) {
	body, err := encodeFiles(files)
	if err != nil {
		return "", err
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (string, error) {
		p, err := agentPage(ctx, tx, token)
		if err != nil {
			return "", err
		}
		var result string
		var same bool
		var outcome string
		err = tx.QueryRowContext(ctx, `SELECT r.id, r.files = $4::jsonb, COALESCE(c.kind,'') FROM agent_events m
			LEFT JOIN agent_events c ON c.page_id = m.page_id AND c.turn_id = m.turn_id AND c.kind <> 'message'
			JOIN revisions r ON r.id = COALESCE(c.revision_id, m.edit_base_id, m.revision_id)
			WHERE m.page_id = $1 AND m.turn_id = $2 AND m.kind = 'message' AND COALESCE(m.edit_base_id, m.revision_id) = $3`,
			p.ID, turnID, base, string(body)).Scan(&result, &same, &outcome)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrConflict
		}
		if err != nil {
			return "", err
		}
		if outcome != "" {
			if outcome != "complete" || !same {
				return "", ErrConflict
			}
			return result, nil
		}
		if !same {
			d, err := agentDraft(ctx, tx, p)
			if err != nil {
				return "", err
			}
			if d.HeadID != base || d.BaseID != p.LiveID {
				return "", ErrConflict
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id, author_id, files) VALUES ($1,$2,$3::jsonb) RETURNING id`,
				p.ID, p.OwnerID, string(body)).Scan(&result); err != nil {
				return "", err
			}
			if err := cloneRevisionImages(ctx, tx, p.ID, base, result); err != nil {
				return "", err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO drafts (page_id,user_id,base_id,head_id) VALUES ($1,$2,$3,$4)
				ON CONFLICT (page_id,user_id) DO UPDATE SET head_id = EXCLUDED.head_id, ai_undo_id = NULL`,
				p.ID, p.OwnerID, d.BaseID, result)
			if err != nil {
				return "", err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_events (page_id,turn_id,kind,revision_id) VALUES ($1,$2,'complete',$3)`, p.ID, turnID, result)
		return result, err
	})
}

// A StopFailure, interrupted turn or rejected edit never publishes local files.
func (s *Store) FailAgentTurn(ctx context.Context, token []byte, turn, base string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		p, err := agentPage(ctx, tx, token)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_events(page_id,turn_id,kind,revision_id)
			SELECT page_id,turn_id,'failed',COALESCE(edit_base_id,revision_id) FROM agent_events m
			WHERE m.page_id=$1 AND m.turn_id=$2 AND $3 IN (m.revision_id,m.edit_base_id) AND m.kind='message'
			AND NOT EXISTS(SELECT 1 FROM agent_events c WHERE c.page_id=m.page_id AND c.turn_id=m.turn_id AND c.kind='complete')
			ON CONFLICT (page_id,turn_id,kind) DO NOTHING`, p.ID, turn, base)
		return err
	})
}

type AgentEvent struct {
	ID      int64
	Kind    string
	Changed bool
}

func (s *Store) AgentCursor(ctx context.Context, pageID string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(id),0) FROM agent_events WHERE page_id=$1`, pageID).Scan(&id)
	return id, err
}

func (s *Store) AgentEvents(ctx context.Context, pageID string, after int64) ([]AgentEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.kind, e.kind='complete' AND e.revision_id <> COALESCE(m.edit_base_id,m.revision_id)
		FROM agent_events e JOIN agent_events m ON m.page_id=e.page_id AND m.turn_id=e.turn_id AND m.kind='message'
		WHERE e.page_id=$1 AND e.id>$2 ORDER BY e.id LIMIT 64`, pageID, after)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (AgentEvent, error) {
		var e AgentEvent
		err := row.Scan(&e.ID, &e.Kind, &e.Changed)
		return e, err
	})
}
