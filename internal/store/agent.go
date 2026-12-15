package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Each code creates an independent connection for one member's draft.
// Store only digests of codes and access tokens.
func (s *Store) PairAgent(ctx context.Context, pageID, userID string, hash []byte, allowSubmitAndPublish bool) (string, error) {
	return s.pairAgent(ctx, pageID, userID, hash, allowSubmitAndPublish, false)
}

// PairCommunityAgent anchors the grant at the shared community root. Only a
// current root admin may opt in to submitting and publishing their own work.
func (s *Store) PairCommunityAgent(ctx context.Context, rootID, userID string, hash []byte, allowSubmitAndPublish bool) (string, error) {
	return s.pairAgent(ctx, rootID, userID, hash, allowSubmitAndPublish, true)
}

func (s *Store) pairAgent(ctx context.Context, pageID, userID string, hash []byte, allowSubmitAndPublish, communityScope bool) (string, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (string, error) {
		// Role changes and issuance must be ordered under the same page lock.
		var p Page
		var err error
		if allowSubmitAndPublish {
			p, err = reviewerPage(ctx, tx, pageID, userID, pagePin)
			err = approvalError(err)
		} else {
			p, err = participantPage(ctx, tx, pageID, userID, pagePin)
		}
		if err != nil {
			return "", err
		}
		if allowSubmitAndPublish && p.IsUnpublished() {
			return "", ErrAgentApproval
		}
		if communityScope && (!p.IsCommunity() || p.IsSubpage()) {
			return "", ErrAgentTargetForbidden
		}
		if err := lockActiveAgentUser(ctx, tx, userID); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_connections WHERE page_id=$1 AND user_id=$2 AND expires_at <= clock_timestamp()`, pageID, userID); err != nil {
			return "", err
		}
		var id string
		err = tx.QueryRowContext(ctx, `INSERT INTO agent_connections
			(page_id, user_id, pair_hash, expires_at, allow_approve, allow_submit, community_scope, allow_create_subpage)
			SELECT p.id, u.id, $3, clock_timestamp() + interval '10 minutes', $4, $4, $5, $5 AND (`+agentAdmin+`)
			FROM pages p, users u WHERE p.id=$1 AND u.id=$2 AND `+agentPermission+`
			AND (NOT $4 OR (`+agentAdmin+`))
			RETURNING id`, pageID, userID, hash, allowSubmitAndPublish, communityScope).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			if allowSubmitAndPublish {
				return "", ErrAgentApproval
			}
			return "", ErrForbidden
		}
		return id, err
	})
}

// Every bearer request must still have access, even after a code was issued.
const agentPermission = `u.approved AND NOT u.suspended AND ` + draftPageOwnership

const agentAdmin = `p.kind='shared' AND EXISTS (SELECT 1 FROM page_admins a WHERE ` + adminOfPage + ` AND a.user_id=u.id)`

const agentAnchorPermission = agentPermission + ` AND (NOT c.community_scope OR (p.kind='shared' AND p.parent_id IS NULL))`

func (s *Store) ExchangeAgent(ctx context.Context, pair, token []byte) error {
	result, err := s.db.ExecContext(ctx, `UPDATE agent_connections c SET pair_hash = NULL, token_hash = $2,
		expires_at = NULL FROM pages p, users u
		WHERE c.pair_hash=$1 AND c.expires_at > clock_timestamp() AND p.id=c.page_id AND u.id=c.user_id AND `+agentAnchorPermission, pair, token)
	return changed(result, err, ErrForbidden)
}

func (s *Store) DisconnectAgent(ctx context.Context, pageID, userID, id string) error {
	query := `DELETE FROM agent_connections WHERE page_id=$1 AND user_id=$2`
	if id != "" {
		result, err := s.db.ExecContext(ctx, query+` AND id=$3`, pageID, userID, id)
		return changed(result, err, ErrNotFound)
	}
	_, err := s.db.ExecContext(ctx, query, pageID, userID)
	return err
}

// CheckAgent rejects unauthorized uploads before reading a large request body.
// The write transaction still locks and rechecks the credential before saving.
func (s *Store) CheckAgent(ctx context.Context, token []byte) error {
	return checkAgent(ctx, s.db, token)
}

func checkAgent(ctx context.Context, q queryer, token []byte) error {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+agentGrantFrom+activeAgentGrant+`)`, token).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrForbidden
	}
	return nil
}

type AgentConnection struct {
	ID                 string
	CreatedAt          time.Time
	ExpiresAt          *time.Time
	CommunityScope     bool
	AllowCreateSubpage bool
	AllowApprove       bool
	AllowSubmit        bool
}

func (s *Store) AgentConnections(ctx context.Context, pageID, userID string) ([]AgentConnection, error) {
	if _, err := participantPage(ctx, s.db, pageID, userID, pageRead); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at, expires_at, community_scope, allow_create_subpage, allow_approve, allow_submit FROM agent_connections
		WHERE page_id=$1 AND user_id=$2 AND token_hash IS NOT NULL AND (expires_at IS NULL OR expires_at > clock_timestamp())
		ORDER BY created_at DESC, id`, pageID, userID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (AgentConnection, error) {
		var c AgentConnection
		err := row.Scan(&c.ID, &c.CreatedAt, &c.ExpiresAt, &c.CommunityScope, &c.AllowCreateSubpage, &c.AllowApprove, &c.AllowSubmit)
		return c, err
	})
}

type AgentSnapshot struct {
	RevisionID string            `json:"revision_id"`
	Files      map[string]string `json:"files"`
	PageKind   string            `json:"page_kind"`
	ImagePaths []string          `json:"image_paths,omitempty"`
}

func (s *Store) AgentMessage(ctx context.Context, token []byte, target AgentTarget, turnID, prompt string) (AgentSnapshot, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (AgentSnapshot, error) {
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePin, false)
		if err != nil {
			return AgentSnapshot{}, err
		}
		d, err := currentDraft(ctx, tx, p, g.userID)
		if err != nil {
			return AgentSnapshot{}, err
		}
		digest := sha256.Sum256([]byte(prompt))
		// A stale draft cannot start a new turn, but an identical transport
		// retry still gets its original snapshot if publication intervened.
		// Uniqueness covers both the draft and the grant. Only the exact
		// page/owner/grant/prompt below is a valid retry.
		if d.BaseID == p.LiveID {
			_, err = tx.ExecContext(ctx, `INSERT INTO agent_events (page_id, user_id, turn_id, kind, revision_id, prompt_hash, connection_id)
				VALUES ($1,$2,$3,'message',$4,$5,$6) ON CONFLICT DO NOTHING`, p.ID, g.userID, turnID, d.HeadID, digest[:], g.id)
			if err != nil {
				return AgentSnapshot{}, err
			}
		}
		snapshot := AgentSnapshot{PageKind: bodyKind(p.Kind, p.Slug)}
		var data []byte
		err = tx.QueryRowContext(ctx, `SELECT e.revision_id, r.files FROM agent_events e
			JOIN revisions r ON r.id = e.revision_id WHERE e.page_id=$1 AND e.user_id=$2 AND turn_id=$3
			AND kind='message' AND prompt_hash=$4 AND connection_id=$5`,
			p.ID, g.userID, turnID, digest[:], g.id).Scan(&snapshot.RevisionID, &data)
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

// Both editors use the member's draft head. Materialize it before locking it
// so even the first run is serialized with the browser initializing the draft.
func currentDraft(ctx context.Context, tx *sql.Tx, p Page, userID string) (Draft, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO drafts (page_id, user_id, base_id, head_id)
		VALUES ($1,$2,$3,$3) ON CONFLICT (page_id,user_id) DO UPDATE
		SET base_id=EXCLUDED.base_id, head_id=EXCLUDED.head_id, ai_undo_id=NULL, ai_undo_epoch=drafts.ai_undo_epoch+1
		WHERE $4 AND drafts.base_id<>EXCLUDED.base_id AND (drafts.base_id=drafts.head_id OR drafts.head_id=EXCLUDED.head_id)`,
		p.ID, userID, p.LiveID, p.Kind == "shared"); err != nil {
		return Draft{}, err
	}
	return scanDraft(tx.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts
		WHERE page_id=$1 AND user_id=$2 FOR UPDATE`, p.ID, userID))
}

// Rebase reads the latest draft head so the agent can reapply its own edits.
func (s *Store) RebaseAgentTurn(ctx context.Context, token []byte, target AgentTarget, turnID string) (AgentSnapshot, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (AgentSnapshot, error) {
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePin, false)
		if err != nil {
			return AgentSnapshot{}, err
		}
		d, err := currentDraft(ctx, tx, p, g.userID)
		if err != nil {
			return AgentSnapshot{}, err
		}
		if d.BaseID != p.LiveID {
			return AgentSnapshot{}, ErrConflict
		}
		var data []byte
		err = tx.QueryRowContext(ctx, `UPDATE agent_events m SET edit_base_id = r.id FROM revisions r
			WHERE m.page_id=$1 AND m.user_id=$2 AND m.turn_id=$3 AND m.kind='message' AND r.page_id=$1 AND r.id=$4
			AND m.connection_id=$5 AND m.revision_id <> r.id AND (m.edit_base_id IS NULL OR m.edit_base_id=r.id)
			AND NOT EXISTS(SELECT 1 FROM agent_events e WHERE e.page_id=m.page_id AND e.user_id=m.user_id AND e.turn_id=m.turn_id AND e.kind<>'message')
			RETURNING r.files`, p.ID, g.userID, turnID, d.HeadID, g.id).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return AgentSnapshot{}, ErrConflict
		}
		if err != nil {
			return AgentSnapshot{}, err
		}
		snapshot := AgentSnapshot{RevisionID: d.HeadID, PageKind: bodyKind(p.Kind, p.Slug)}
		if err := json.Unmarshal(data, &snapshot.Files); err != nil {
			return snapshot, err
		}
		snapshot.ImagePaths, err = revisionImagePaths(ctx, tx, p.ID, snapshot.RevisionID)
		return snapshot, err
	})
}

// A turn stages changes only if its pinned revision is still the draft head.
// Publishing still requires browser Apply or community proposal approval.
func (s *Store) FinishAgentTurn(ctx context.Context, token []byte, target AgentTarget, turnID, base string, files map[string]string) (string, error) {
	body, err := encodeFiles(files)
	if err != nil {
		return "", err
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (string, error) {
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePin, false)
		if err != nil {
			return "", err
		}
		var result string
		var same bool
		var outcome string
		err = tx.QueryRowContext(ctx, `SELECT r.id, r.files = $5::jsonb, COALESCE(c.kind,'') FROM agent_events m
			LEFT JOIN agent_events c ON c.page_id=m.page_id AND c.user_id=m.user_id AND c.turn_id=m.turn_id AND c.kind<>'message'
			JOIN revisions r ON r.id = COALESCE(c.revision_id, m.edit_base_id, m.revision_id)
			WHERE m.page_id=$1 AND m.user_id=$2 AND m.turn_id=$3 AND m.kind='message'
			AND COALESCE(m.edit_base_id,m.revision_id)=$4 AND m.connection_id=$6`,
			p.ID, g.userID, turnID, base, string(body), g.id).Scan(&result, &same, &outcome)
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
			d, err := currentDraft(ctx, tx, p, g.userID)
			if err != nil {
				return "", err
			}
			if d.HeadID != base || d.BaseID != p.LiveID {
				return "", ErrConflict
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id, author_id, files) VALUES ($1,$2,$3::jsonb) RETURNING id`,
				p.ID, g.userID, string(body)).Scan(&result); err != nil {
				return "", err
			}
			if err := cloneRevisionImages(ctx, tx, p.ID, base, result); err != nil {
				return "", err
			}
			_, err = tx.ExecContext(ctx, `UPDATE drafts SET head_id=$3, ai_undo_id=NULL WHERE page_id=$1 AND user_id=$2`,
				p.ID, g.userID, result)
			if err != nil {
				return "", err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_events (page_id,user_id,turn_id,kind,revision_id,connection_id)
			VALUES ($1,$2,$3,'complete',$4,$5)`, p.ID, g.userID, turnID, result, g.id)
		return result, err
	})
}

// A StopFailure, interrupted turn or rejected edit never publishes local files.
func (s *Store) FailAgentTurn(ctx context.Context, token []byte, target AgentTarget, turn, base string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePin, false)
		if err != nil {
			return err
		}
		var matched bool
		err = tx.QueryRowContext(ctx, `WITH message AS (
			SELECT page_id,user_id,turn_id,COALESCE(edit_base_id,revision_id) AS revision_id,connection_id FROM agent_events m
			WHERE m.page_id=$1 AND m.user_id=$2 AND m.turn_id=$3 AND $4 IN (m.revision_id,m.edit_base_id) AND m.kind='message' AND m.connection_id=$5
			AND NOT EXISTS(SELECT 1 FROM agent_events c WHERE c.page_id=m.page_id AND c.user_id=m.user_id AND c.turn_id=m.turn_id AND c.kind='complete')
		), failure AS (
			INSERT INTO agent_events(page_id,user_id,turn_id,kind,revision_id,connection_id)
			SELECT page_id,user_id,turn_id,'failed',revision_id,connection_id FROM message
			ON CONFLICT (page_id,user_id,turn_id,kind) DO NOTHING
		) SELECT EXISTS(SELECT 1 FROM message)`, p.ID, g.userID, turn, base, g.id).Scan(&matched)
		// Legacy grants treated a missed failure as a no-op. An existing
		// failure still makes a valid retry, even though nothing is inserted.
		if err == nil && g.communityScope && !matched {
			return ErrConflict
		}
		return err
	})
}

type AgentEvent struct {
	ID      int64
	Kind    string
	Changed bool
}

func (s *Store) AgentCursor(ctx context.Context, pageID, userID string) (int64, error) {
	if _, err := participantPage(ctx, s.db, pageID, userID, pageRead); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(id),0) FROM agent_events WHERE page_id=$1 AND user_id=$2`, pageID, userID).Scan(&id)
	return id, err
}

func (s *Store) AgentEvents(ctx context.Context, pageID, userID string, after int64) ([]AgentEvent, error) {
	if _, err := participantPage(ctx, s.db, pageID, userID, pageRead); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.kind, e.kind='complete' AND e.revision_id <> COALESCE(m.edit_base_id,m.revision_id)
		FROM agent_events e JOIN agent_events m ON m.page_id=e.page_id AND m.user_id=e.user_id AND m.turn_id=e.turn_id AND m.kind='message'
		WHERE e.page_id=$1 AND e.user_id=$2 AND e.id>$3 ORDER BY e.id LIMIT 64`, pageID, userID, after)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (AgentEvent, error) {
		var e AgentEvent
		err := row.Scan(&e.ID, &e.Kind, &e.Changed)
		return e, err
	})
}
