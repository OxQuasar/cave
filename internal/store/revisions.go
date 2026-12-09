package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/OxQuasar/cave/internal/draft"
)

const draftColumns = `page_id::text, user_id::text, base_id::text, head_id::text, ai_undo_id IS NOT NULL, ai_undo_epoch`

func scanDraft(row scanner) (Draft, error) {
	var d Draft
	err := row.Scan(&d.PageID, &d.UserID, &d.BaseID, &d.HeadID, &d.CanUndoAI, &d.undoEpoch)
	return d, err
}

func (s *Store) GetDraft(ctx context.Context, pageID, userID string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, err := participantPage(ctx, tx, pageID, userID, pagePin)
		if err != nil {
			return Draft{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO drafts (page_id, user_id, base_id, head_id)
			VALUES ($1, $2, $3, $3) ON CONFLICT (page_id, user_id) DO NOTHING`, pageID, userID, p.LiveID); err != nil {
			return Draft{}, err
		}
		d, err := scanDraft(tx.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts WHERE page_id = $1 AND user_id = $2`, pageID, userID))
		return d, lookupError(err)
	})
}

// RestartDraft discards the draft pointer, not any revision or proposal. It is
// only allowed for a stale base and the head the caller explicitly confirmed.
func (s *Store) RestartDraft(ctx context.Context, pageID, userID, expectedHead string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, err := participantPage(ctx, tx, pageID, userID, pagePin)
		if err != nil {
			return Draft{}, err
		}
		d, err := scanDraft(tx.QueryRowContext(ctx, `UPDATE drafts SET base_id = $4, head_id = $4, ai_undo_id = NULL
			WHERE page_id = $1 AND user_id = $2 AND head_id = $3 AND base_id <> $4
			RETURNING `+draftColumns, pageID, userID, expectedHead, p.LiveID))
		if errors.Is(err, sql.ErrNoRows) {
			return Draft{}, ErrConflict
		}
		return d, lookupError(err)
	})
}

func seedRevision(ctx context.Context, tx *sql.Tx, pageID, revisionID string, files map[string]string) error {
	body, err := encodeFiles(files)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO revisions (id, page_id, files) VALUES ($1, $2, $3::jsonb)`, revisionID, pageID, string(body))
	return err
}

func encodeFiles(files map[string]string) ([]byte, error) {
	if err := draft.Validate(files); err != nil {
		return nil, err
	}
	return json.Marshal(files)
}

// CommitAIEdit saves a batch and remembers the head from before the run.
// Only the first changed batch replaces the undo point.
func (s *Store) CommitAIEdit(ctx context.Context, d Draft, files map[string]string, first bool) (Revision, error) {
	body, err := encodeFiles(files)
	if err != nil {
		return Revision{}, err
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (Revision, error) {
		p, err := participantPage(ctx, tx, d.PageID, d.UserID, pagePin)
		if err != nil {
			return Revision{}, err
		}
		if d.BaseID != p.LiveID {
			return Revision{}, ErrConflict
		}
		r := Revision{PageID: p.ID}
		if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id, author_id, files)
			VALUES ($1, $2, $3::jsonb) RETURNING id::text`, p.ID, d.UserID, string(body)).Scan(&r.ID); err != nil {
			return Revision{}, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE drafts SET head_id = $5,
				ai_undo_id = CASE WHEN $6::boolean THEN head_id ELSE ai_undo_id END
			WHERE page_id = $1 AND user_id = $2 AND head_id = $3 AND base_id = $4 AND ai_undo_epoch = $7`,
			p.ID, d.UserID, d.HeadID, d.BaseID, r.ID, first, d.undoEpoch)
		if err := changed(result, err, ErrConflict); err != nil {
			return Revision{}, err
		}
		if err := cloneRevisionImages(ctx, tx, p.ID, d.HeadID, r.ID); err != nil {
			return Revision{}, err
		}
		// Return our own copy of the snapshot, not the caller's map.
		if err := json.Unmarshal(body, &r.Files); err != nil {
			return Revision{}, err
		}
		return r, nil
	})
}

// UndoAIEdit rewinds only the draft head the user saw. No live page or pinned
// proposal changes, and a newer edit in another tab cannot be overwritten.
func (s *Store) UndoAIEdit(ctx context.Context, d Draft) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		p, err := participantPage(ctx, tx, d.PageID, d.UserID, pagePin)
		if err != nil {
			return err
		}
		if d.BaseID != p.LiveID {
			return ErrConflict
		}
		// An older AI run may still hold the revision we're restoring. The
		// epoch prevents that run from committing after this rewind.
		result, err := tx.ExecContext(ctx, `UPDATE drafts SET head_id = ai_undo_id, ai_undo_id = NULL, ai_undo_epoch = ai_undo_epoch + 1
			WHERE page_id = $1 AND user_id = $2 AND head_id = $3 AND base_id = $4 AND ai_undo_id IS NOT NULL`,
			d.PageID, d.UserID, d.HeadID, d.BaseID)
		return changed(result, err, ErrConflict)
	})
}

// Revision reads a page-scoped snapshot; the caller must first check access.
func (s *Store) Revision(ctx context.Context, pageID, revisionID string) (Revision, error) {
	var r Revision
	var body []byte
	if err := s.db.QueryRowContext(ctx, `SELECT id::text, page_id::text, files::text FROM revisions WHERE page_id = $1 AND id = $2`,
		pageID, revisionID).Scan(&r.ID, &r.PageID, &body); err != nil {
		return Revision{}, lookupError(err)
	}
	if err := json.Unmarshal(body, &r.Files); err != nil {
		return Revision{}, fmt.Errorf("decode revision %s: %w", r.ID, err)
	}
	return r, nil
}

// RevisionLayout reads only the layout file from an authorized revision.
func (s *Store) RevisionLayout(ctx context.Context, pageID, revisionID string) (draft.Layout, error) {
	var body sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT files->>$3::text FROM revisions WHERE page_id = $1 AND id = $2`, pageID, revisionID, draft.LayoutPath).Scan(&body); err != nil {
		return draft.Layout{}, lookupError(err)
	}
	files := map[string]string{}
	if body.Valid {
		files[draft.LayoutPath] = body.String
	}
	return draft.PageLayout(files)
}

func lockDraft(ctx context.Context, tx *sql.Tx, expected Draft) (Draft, error) {
	d, err := scanDraft(tx.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts
		WHERE page_id = $1 AND user_id = $2 FOR UPDATE`, expected.PageID, expected.UserID))
	if err != nil {
		return Draft{}, lookupError(err)
	}
	if d.BaseID != expected.BaseID || d.HeadID != expected.HeadID {
		return Draft{}, ErrConflict
	}
	return d, nil
}

const proposalColumns = `id::text, page_id::text, author_id::text, base_id::text, candidate_id::text, status`

func scanProposal(row scanner) (Proposal, error) {
	var p Proposal
	err := row.Scan(&p.ID, &p.PageID, &p.AuthorID, &p.BaseID, &p.CandidateID, &p.Status)
	return p, lookupError(err)
}

func (s *Store) Submit(ctx context.Context, d Draft) (Proposal, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Proposal, error) {
		page, err := participantPage(ctx, tx, d.PageID, d.UserID, pagePin)
		if err != nil {
			return Proposal{}, err
		}
		if page.Kind != "shared" {
			return Proposal{}, ErrForbidden
		}
		d, err := lockDraft(ctx, tx, d)
		if err != nil {
			return Proposal{}, err
		}
		if d.BaseID != page.LiveID || d.BaseID == d.HeadID {
			return Proposal{}, ErrConflict
		}
		p, err := scanProposal(tx.QueryRowContext(ctx, `INSERT INTO proposals (page_id, author_id, base_id, candidate_id)
			SELECT candidate.page_id, candidate.author_id, base.id, candidate.id
			FROM revisions candidate JOIN revisions base ON base.page_id = candidate.page_id
			WHERE candidate.page_id = $1 AND candidate.author_id = $2 AND base.id = $3 AND candidate.id = $4
			AND (candidate.files <> base.files OR EXISTS (
				SELECT name FROM revision_images WHERE page_id=$1 AND revision_id=candidate.id
				EXCEPT SELECT name FROM revision_images WHERE page_id=$1 AND revision_id=base.id
			))
			ON CONFLICT DO NOTHING RETURNING `+proposalColumns, d.PageID, d.UserID, d.BaseID, d.HeadID))
		if errors.Is(err, ErrNotFound) {
			return Proposal{}, ErrConflict
		}
		return p, err
	})
}

// Proposals on community pages are public; only admins decide them.
const publicProposals = `SELECT pr.id::text, pr.page_id::text, pr.author_id::text, pr.base_id::text, pr.candidate_id::text, pr.status,
	u.alias, pr.created_at FROM proposals pr JOIN pages pg ON pg.id = pr.page_id AND pg.kind = 'shared' JOIN users u ON u.id = pr.author_id`

func scanPublicProposal(row scanner) (Proposal, error) {
	var p Proposal
	err := row.Scan(&p.ID, &p.PageID, &p.AuthorID, &p.BaseID, &p.CandidateID, &p.Status, &p.Author.Alias, &p.CreatedAt)
	p.Author.ID, p.CreatedAt = p.AuthorID, p.CreatedAt.UTC()
	return p, lookupError(err)
}

// Proposals lists a community page's proposals, newest first, for anyone.
func (s *Store) Proposals(ctx context.Context, pageID string) ([]Proposal, error) {
	rows, err := s.db.QueryContext(ctx, publicProposals+` WHERE pr.page_id = $1 ORDER BY pr.created_at DESC, pr.id`, pageID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPublicProposal)
}

func (s *Store) ReviewProposal(ctx context.Context, pageID, proposalID string) (Proposal, error) {
	return scanPublicProposal(s.db.QueryRowContext(ctx, publicProposals+` WHERE pr.page_id = $1 AND pr.id = $2`, pageID, proposalID))
}

func (s *Store) Decide(ctx context.Context, pageID, proposalID, reviewerID string, approve bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := reviewerPage(ctx, tx, pageID, reviewerID, pagePublish); err != nil {
			return err
		}
		p, err := scanProposal(tx.QueryRowContext(ctx, `SELECT `+proposalColumns+` FROM proposals WHERE page_id = $1 AND id = $2 FOR UPDATE`, pageID, proposalID))
		if err != nil {
			return err
		}
		if p.Status != "pending" {
			return ErrConflict
		}
		status := "rejected"
		if approve {
			if err := publish(ctx, tx, pageID, p.BaseID, p.CandidateID); err != nil {
				return err
			}
			status = "approved"
		}
		result, err := tx.ExecContext(ctx, `UPDATE proposals SET status = $3 WHERE page_id = $1 AND id = $2 AND status = 'pending'`, pageID, proposalID, status)
		return changed(result, err, ErrConflict)
	})
}

func (s *Store) ApplyPersonal(ctx context.Context, d Draft) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		page, err := participantPage(ctx, tx, d.PageID, d.UserID, pagePublish)
		if err != nil {
			return err
		}
		if page.Kind != "personal" {
			return ErrForbidden
		}
		d, err := lockDraft(ctx, tx, d)
		if err != nil {
			return err
		}
		if d.BaseID == d.HeadID {
			return ErrConflict
		}
		if err := publish(ctx, tx, d.PageID, d.BaseID, d.HeadID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE drafts SET base_id = head_id, ai_undo_id = NULL WHERE page_id = $1 AND user_id = $2`, d.PageID, d.UserID)
		return changed(result, err, ErrConflict)
	})
}

// SetPersonalPublication pins the exact owner-visible draft, or clears the
// public pin when no draft is supplied. It never advances the private save.
func (s *Store) SetPersonalPublication(ctx context.Context, pageID, userID, expectedPublished string, draft *Draft) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		page, err := permittedPage(ctx, tx, pageID, userID, pagePublish, `p.kind = 'personal' AND p.owner_id = $2 AND EXISTS (
			SELECT 1 FROM users u WHERE u.id = $2 AND u.approved AND NOT u.suspended)`)
		if err != nil {
			return err
		}
		if page.PublishedID != expectedPublished {
			return ErrConflict
		}
		next := ""
		if draft != nil {
			d, err := lockDraft(ctx, tx, Draft{PageID: pageID, UserID: userID, BaseID: draft.BaseID, HeadID: draft.HeadID})
			if err != nil {
				return err
			}
			if d.BaseID != page.LiveID {
				return ErrConflict
			}
			next = d.HeadID
		}
		if next == page.PublishedID {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE pages SET published_id = NULLIF($2, '')::uuid WHERE id = $1`, pageID, next)
		return err
	})
}

func publish(ctx context.Context, tx *sql.Tx, pageID, baseID, candidateID string) error {
	result, err := tx.ExecContext(ctx, `UPDATE pages SET live_id = $3 WHERE id = $1 AND live_id = $2`, pageID, baseID, candidateID)
	return changed(result, err, ErrConflict)
}
