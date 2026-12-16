package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/OxQuasar/cave/internal/draft"
)

const draftColumns = `page_id::text, user_id::text, base_id::text, head_id::text, ai_undo_id IS NOT NULL, ai_undo_epoch,
	COALESCE(saved_id::text, ''), COALESCE(saved_base_id::text, '')`

func scanDraft(row scanner) (Draft, error) {
	var d Draft
	err := row.Scan(&d.PageID, &d.UserID, &d.BaseID, &d.HeadID, &d.CanUndoAI, &d.undoEpoch, &d.SavedID, &d.savedBaseID)
	return d, err
}

func (s *Store) GetDraft(ctx context.Context, pageID, userID string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, err := participantPage(ctx, tx, pageID, userID, pagePin)
		if err != nil {
			return Draft{}, err
		}
		return currentDraft(ctx, tx, p, userID)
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

// Submit saves the exact draft head for review, replacing only the pending
// proposal for this draft. The proposal ID and its discussion stay intact.
func (s *Store) Submit(ctx context.Context, d Draft) (Proposal, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Proposal, error) {
		page, err := sharedCheckpointPage(ctx, tx, d)
		if err != nil {
			return Proposal{}, err
		}
		d, err := lockDraft(ctx, tx, d)
		if err != nil {
			return Proposal{}, err
		}
		return submitDraft(ctx, tx, page, d, false)
	})
}

// submitDraft requires a pinned page and an exact, locked draft. Agents can
// reuse an identical pending proposal to retry without changing its timestamps.
func submitDraft(ctx context.Context, tx *sql.Tx, page Page, d Draft, reusePending bool) (Proposal, error) {
	if err := checkSubmission(page, d); err != nil {
		return Proposal{}, err
	}
	p, err := scanProposal(tx.QueryRowContext(ctx, `INSERT INTO proposals (page_id, author_id, base_id, candidate_id)
		SELECT candidate.page_id, candidate.author_id, base.id, candidate.id`+submissionCandidate+`
		ON CONFLICT (page_id, author_id) WHERE status = 'pending' DO UPDATE
		SET base_id = excluded.base_id, candidate_id = excluded.candidate_id, updated_at = clock_timestamp()
		WHERE (proposals.base_id, proposals.candidate_id) IS DISTINCT FROM (excluded.base_id, excluded.candidate_id)
		RETURNING `+proposalColumns, d.PageID, d.UserID, d.BaseID, d.HeadID))
	if reusePending && errors.Is(err, ErrNotFound) {
		p, err = pendingDraftProposal(ctx, tx, d)
	}
	if errors.Is(err, ErrNotFound) {
		return Proposal{}, ErrConflict
	}
	return p, err
}

func pendingDraftProposal(ctx context.Context, tx *sql.Tx, d Draft) (Proposal, error) {
	return scanProposal(tx.QueryRowContext(ctx, `SELECT `+proposalColumns+` FROM proposals
		WHERE page_id=$1 AND author_id=$2 AND base_id=$3 AND candidate_id=$4 AND status='pending'`, d.PageID, d.UserID, d.BaseID, d.HeadID))
}

// submitFirstPublication requires an unpublished page locked with pagePublish
// and the exact locked draft. Never use the ordinary replacement upsert here.
func submitFirstPublication(ctx context.Context, tx *sql.Tx, page Page, d Draft) (Proposal, error) {
	if err := checkSubmission(page, d); err != nil {
		return Proposal{}, err
	}
	// UI removal does not erase a review decision. Check blockers before replay.
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM proposals WHERE page_id=$1 AND (
		(status='pending' AND (author_id, base_id, candidate_id) <> ($2::uuid, $3::uuid, $4::uuid)) OR
		(status='rejected' AND author_id=$2 AND candidate_id=$4)))`, d.PageID, d.UserID, d.BaseID, d.HeadID).Scan(&blocked); err != nil {
		return Proposal{}, err
	}
	if blocked {
		return Proposal{}, ErrFirstPublicationConflict
	}
	if p, err := pendingDraftProposal(ctx, tx, d); !errors.Is(err, ErrNotFound) {
		return p, err
	}
	p, err := scanProposal(tx.QueryRowContext(ctx, `INSERT INTO proposals (page_id, author_id, base_id, candidate_id)
		SELECT candidate.page_id, candidate.author_id, base.id, candidate.id`+submissionCandidate+`
		ON CONFLICT (page_id, author_id) WHERE status='pending' DO NOTHING
		RETURNING `+proposalColumns, d.PageID, d.UserID, d.BaseID, d.HeadID))
	if errors.Is(err, ErrNotFound) {
		return Proposal{}, ErrConflict
	}
	return p, err
}

const submissionCandidate = ` FROM revisions candidate JOIN revisions base ON base.page_id = candidate.page_id
	WHERE candidate.page_id=$1 AND candidate.author_id=$2 AND base.id=$3 AND candidate.id=$4
	AND (candidate.files <> base.files OR EXISTS (
		SELECT name FROM revision_images WHERE page_id=$1 AND revision_id=candidate.id
		EXCEPT SELECT name FROM revision_images WHERE page_id=$1 AND revision_id=base.id
	))`

// CheckDraftSubmission checks an exact revision without creating a proposal.
func (s *Store) CheckDraftSubmission(ctx context.Context, d Draft) (Page, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Page, error) {
		p, err := sharedCheckpointPage(ctx, tx, d)
		if err != nil {
			return Page{}, err
		}
		d, err := lockDraft(ctx, tx, d)
		if err != nil {
			return Page{}, err
		}
		return p, checkNewProposal(ctx, tx, p, d)
	})
}

func checkNewProposal(ctx context.Context, tx *sql.Tx, p Page, d Draft) error {
	if err := checkSubmission(p, d); err != nil {
		return err
	}
	var ready bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+submissionCandidate+`
		AND NOT EXISTS (SELECT 1 FROM proposals WHERE page_id=$1 AND author_id=$2
		AND base_id=$3 AND candidate_id=$4 AND status='pending'))`, d.PageID, d.UserID, d.BaseID, d.HeadID).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return ErrConflict
	}
	return nil
}

func checkSubmission(p Page, d Draft) error {
	if !p.IsCommunity() || !p.MayEdit(d.UserID) {
		return ErrForbidden
	}
	if d.BaseID != p.LiveID || d.BaseID == d.HeadID {
		return ErrConflict
	}
	return nil
}

// For a hidden page, only its owner and current community reviewers may
// discuss submitted snapshots. p is the exact page and u the actor.
const proposalVisibility = `(p.kind='shared' OR p.unpublished_owner_id=u.id OR EXISTS (
	SELECT 1 FROM page_admins a WHERE ` + adminOfPage + ` AND a.user_id=u.id))`

// Hidden proposal reads must check the same snapshot as their result. The
// caller supplies a fixed SQL parameter for the viewer (blank if signed out).
func proposalViewer(viewerParam string) string {
	return `(p.kind='shared' OR EXISTS (SELECT 1 FROM users u WHERE u.id=NULLIF(` + viewerParam + `,'')::uuid
		AND u.approved AND NOT u.suspended AND ` + proposalVisibility + `))`
}

// ProposalPage authorizes access to a proposal surface, not to the draft.
// A reviewer who doesn't own a hidden page can't discover it before submission.
func (s *Store) ProposalPage(ctx context.Context, pageID, userID string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.id=$1 AND `+communityPageKind+`
		AND `+proposalViewer("$2")+`
		AND (p.kind='shared' OR p.unpublished_owner_id=NULLIF($2,'')::uuid OR EXISTS (
			SELECT 1 FROM proposals pr WHERE pr.page_id=p.id AND pr.removed_at IS NULL))`, pageID, userID))
}

const visibleProposalRows = `SELECT pr.id::text, pr.page_id::text, pr.author_id::text, pr.base_id::text, pr.candidate_id::text, pr.status,
	author.alias, pr.created_at, pr.updated_at, (SELECT count(*) FROM proposal_likes l WHERE l.proposal_id=pr.id)
	FROM proposals pr JOIN pages p ON p.id=pr.page_id AND ` + communityPageKind + ` JOIN users author ON author.id=pr.author_id
	WHERE pr.removed_at IS NULL AND pr.page_id=$1`

func scanPublicProposal(row scanner) (Proposal, error) {
	var p Proposal
	var updated sql.NullTime
	err := row.Scan(&p.ID, &p.PageID, &p.AuthorID, &p.BaseID, &p.CandidateID, &p.Status, &p.Author.Alias, &p.CreatedAt, &updated, &p.Likes)
	p.Author.ID, p.CreatedAt, p.UpdatedAt = p.AuthorID, p.CreatedAt.UTC(), updated.Time.UTC()
	return p, lookupError(err)
}

// Proposals lists public submissions, newest first.
func (s *Store) Proposals(ctx context.Context, pageID string) ([]Proposal, error) {
	return s.ProposalsForViewer(ctx, pageID, "")
}

func (s *Store) ProposalsForViewer(ctx context.Context, pageID, userID string) ([]Proposal, error) {
	return s.proposalList(ctx, visibleProposalRows+` AND `+proposalViewer("$2"), pageID, userID)
}

func (s *Store) proposalList(ctx context.Context, query string, args ...any) ([]Proposal, error) {
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY coalesce(pr.updated_at, pr.created_at) DESC, pr.id`, args...)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPublicProposal)
}

// ReviewProposal reads an exact public submission.
func (s *Store) ReviewProposal(ctx context.Context, pageID, proposalID string) (Proposal, error) {
	return s.ReviewProposalForViewer(ctx, pageID, proposalID, "")
}

func (s *Store) ReviewProposalForViewer(ctx context.Context, pageID, proposalID, userID string) (Proposal, error) {
	return scanPublicProposal(s.db.QueryRowContext(ctx, visibleProposalRows+` AND pr.id=$2 AND `+proposalViewer("$3"), pageID, proposalID, userID))
}

// Decide binds the review decision to the candidate the admin actually saw.
func (s *Store) Decide(ctx context.Context, pageID, proposalID, reviewerID, expectedCandidateID string, approve bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if approve {
			if err := lockCommunityNames(ctx, tx); err != nil {
				return err
			}
		}
		page, err := reviewerPage(ctx, tx, pageID, reviewerID, pagePublish)
		if err != nil {
			return err
		}
		return decideProposal(ctx, tx, page, proposalID, expectedCandidateID, "", approve)
	})
}

// The caller must hold the page's review lock. An agent supplies its owner's ID
// as requiredAuthor; ordinary human review is not restricted by authorship.
func decideProposal(ctx context.Context, tx *sql.Tx, page Page, proposalID, expectedCandidateID, requiredAuthor string, approve bool) error {
	p, err := scanProposal(tx.QueryRowContext(ctx, `SELECT `+proposalColumns+` FROM proposals WHERE page_id = $1 AND id = $2 FOR UPDATE`, page.ID, proposalID))
	if err != nil {
		return err
	}
	if requiredAuthor != "" && p.AuthorID != requiredAuthor {
		return ErrForbidden
	}
	if p.Status == "superseded" || p.CandidateID != expectedCandidateID {
		return ErrProposalChanged
	}
	if p.Status != "pending" {
		return ErrConflict
	}
	status := "rejected"
	if approve {
		if err := publish(ctx, tx, page.ID, p.BaseID, p.CandidateID); err != nil {
			return err
		}
		if page.IsUnpublished() {
			if _, err := assignPublicSlug(ctx, tx, page); err != nil {
				return err
			}
		}
		status = "approved"
	}
	result, err := tx.ExecContext(ctx, `UPDATE proposals SET status = $3 WHERE page_id = $1 AND id = $2 AND status = 'pending'`, page.ID, proposalID, status)
	return changed(result, err, ErrConflict)
}

// RemoveProposal hides a decided proposal without touching its revision or discussion.
func (s *Store) RemoveProposal(ctx context.Context, pageID, proposalID, adminID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := reviewerPage(ctx, tx, pageID, adminID, pagePublish); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM proposals
			WHERE page_id=$1 AND id=$2 AND removed_at IS NULL`, pageID, proposalID).Scan(&status); err != nil {
			return lookupError(err)
		}
		if status != "approved" && status != "rejected" {
			return ErrConflict
		}
		result, err := tx.ExecContext(ctx, `UPDATE proposals SET removed_at=clock_timestamp() WHERE page_id=$1 AND id=$2`, pageID, proposalID)
		return changed(result, err, ErrNotFound)
	})
}

// SaveDraftCheckpoint saves an exact draft privately, without publishing or submitting.
func (s *Store) SaveDraftCheckpoint(ctx context.Context, expected Draft) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, err := permittedPage(ctx, tx, expected.PageID, expected.UserID, pagePublish, activeMemberDraft)
		if err != nil {
			return Draft{}, err
		}
		d, err := lockDraft(ctx, tx, expected)
		if err != nil {
			return Draft{}, err
		}
		if p.Kind == "shared" && d.SavedID != expected.SavedID {
			return Draft{}, ErrConflict
		}
		return checkpointDraft(ctx, tx, p, d)
	})
}

// The caller holds the page and draft locks and has checked the expected head.
func checkpointDraft(ctx context.Context, tx *sql.Tx, p Page, d Draft) (Draft, error) {
	if d.HeadID == d.BaseID || d.HeadID == d.SavedID {
		return Draft{}, ErrConflict
	}
	switch p.Kind {
	case "personal":
		if err := savePersonalRevision(ctx, tx, d, false); err != nil {
			return Draft{}, err
		}
		d.BaseID = d.HeadID
	case "shared":
		result, err := tx.ExecContext(ctx, `UPDATE drafts SET saved_id = head_id, saved_base_id = base_id, ai_undo_id = NULL, ai_undo_epoch = ai_undo_epoch + 1
			WHERE page_id = $1 AND user_id = $2`, d.PageID, d.UserID)
		if err := changed(result, err, ErrConflict); err != nil {
			return Draft{}, err
		}
		d.SavedID, d.savedBaseID = d.HeadID, d.BaseID
		d.undoEpoch++
	default:
		return Draft{}, ErrForbidden
	}
	d.CanUndoAI = false
	return d, nil
}

func sharedCheckpointPage(ctx context.Context, tx *sql.Tx, d Draft) (Page, error) {
	return permittedPage(ctx, tx, d.PageID, d.UserID, pagePin, communityPageKind+` AND `+activeMemberDraft)
}

// CancelSharedChanges restores the saved snapshot and its original merge base,
// or starts from the published revision if there is no save or it's already open.
func (s *Store) CancelSharedChanges(ctx context.Context, expected Draft, expectedPublished string) (restoredPublished bool, err error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		p, err := sharedCheckpointPage(ctx, tx, expected)
		if err != nil {
			return false, err
		}
		d, err := lockDraft(ctx, tx, expected)
		if err != nil {
			return false, err
		}
		if p.LiveID != expectedPublished || d.SavedID != expected.SavedID || d.HeadID == p.LiveID {
			return false, ErrConflict
		}
		if d.SavedID == "" || d.HeadID == d.SavedID || d.SavedID == p.LiveID {
			return true, rewindDraft(ctx, tx, d, p.LiveID, p.LiveID)
		}
		return false, rewindDraft(ctx, tx, d, d.savedBaseID, d.SavedID)
	})
}

// savePersonalRevision advances the private checkpoint and, optionally, the
// public pin. The caller holds the page and draft locks.
func savePersonalRevision(ctx context.Context, tx *sql.Tx, d Draft, makePublic bool) error {
	result, err := tx.ExecContext(ctx, `UPDATE pages SET live_id = $3,
		published_id = CASE WHEN $4::boolean THEN $3 ELSE published_id END
		WHERE id = $1 AND live_id = $2`, d.PageID, d.BaseID, d.HeadID, makePublic)
	if err := changed(result, err, ErrConflict); err != nil {
		return err
	}
	result, err = tx.ExecContext(ctx, `UPDATE drafts SET base_id = head_id, ai_undo_id = NULL WHERE page_id = $1 AND user_id = $2`, d.PageID, d.UserID)
	return changed(result, err, ErrConflict)
}

// lockPersonalDraft pins the public and privately saved revisions so actions
// can only change the exact draft and publication state the owner saw.
func lockPersonalDraft(ctx context.Context, tx *sql.Tx, d Draft, expectedPublished string, lock string) (Page, Draft, error) {
	page, err := permittedPage(ctx, tx, d.PageID, d.UserID, lock, `p.kind = 'personal' AND p.owner_id = $2 AND EXISTS (
		SELECT 1 FROM users u WHERE u.id = $2 AND u.approved AND NOT u.suspended)`)
	if err != nil {
		return Page{}, Draft{}, err
	}
	if page.PublishedID != expectedPublished || page.LiveID != d.BaseID {
		return Page{}, Draft{}, ErrConflict
	}
	d, err = lockDraft(ctx, tx, d)
	return page, d, err
}

// PublishPersonal saves and publishes the exact owner-visible draft atomically.
func (s *Store) PublishPersonal(ctx context.Context, d Draft, expectedPublished string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		page, d, err := lockPersonalDraft(ctx, tx, d, expectedPublished, pagePublish)
		if err != nil {
			return err
		}
		if d.HeadID == page.PublishedID {
			return ErrConflict
		}
		return savePersonalRevision(ctx, tx, d, true)
	})
}

// CancelPersonalChanges rewinds the draft to the private save, then from that
// checkpoint to the published version. Neither checkpoint is modified.
func (s *Store) CancelPersonalChanges(ctx context.Context, d Draft, expectedPublished string) (restoredPublished bool, err error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		page, d, err := lockPersonalDraft(ctx, tx, d, expectedPublished, pagePin)
		if err != nil {
			return false, err
		}
		usePublished := d.HeadID == d.BaseID
		target := d.BaseID
		if usePublished {
			target = page.PublishedID
		}
		if target == "" || d.HeadID == page.PublishedID || d.HeadID == target {
			return false, ErrConflict
		}
		return usePublished, rewindDraft(ctx, tx, d, d.BaseID, target)
	})
}

func rewindDraft(ctx context.Context, tx *sql.Tx, d Draft, base, head string) error {
	result, err := tx.ExecContext(ctx, `UPDATE drafts SET base_id = $3, head_id = $4, ai_undo_id = NULL, ai_undo_epoch = ai_undo_epoch + 1
		WHERE page_id = $1 AND user_id = $2`, d.PageID, d.UserID, base, head)
	return changed(result, err, ErrConflict)
}

func publish(ctx context.Context, tx *sql.Tx, pageID, baseID, candidateID string) error {
	result, err := tx.ExecContext(ctx, `UPDATE pages SET live_id=$3, kind='shared', unpublished_owner_id=NULL
		WHERE id=$1 AND kind IN ('shared','unpublished') AND live_id=$2`, pageID, baseID, candidateID)
	return changed(result, err, ErrConflict)
}
