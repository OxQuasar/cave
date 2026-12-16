package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrAgentApproval            = errors.New("this pairing cannot approve this proposal")
	ErrAgentSubmission          = errors.New("this pairing cannot submit proposals")
	ErrFirstPublicationConflict = errors.New("first-publication precondition is not met")
)

// AgentSaveDraft checkpoints the exact head, without submitting or publishing.
func (s *Store) AgentSaveDraft(ctx context.Context, token []byte, target AgentTarget, revisionID string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePublish, false)
		if err != nil {
			return Draft{}, err
		}
		d, err := agentActionDraft(ctx, tx, p.ID, g.userID, revisionID)
		if err != nil {
			return Draft{}, err
		}
		return checkpointDraft(ctx, tx, p, d)
	})
}

func agentActionDraft(ctx context.Context, tx *sql.Tx, pageID, userID, revisionID string) (Draft, error) {
	d, err := scanDraft(tx.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts WHERE page_id=$1 AND user_id=$2 FOR UPDATE`, pageID, userID))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && d.HeadID != revisionID) {
		return Draft{}, ErrConflict
	}
	return d, err
}

// AgentPrepareSubmission returns the current, exact candidate the signed-in
// owner may confirm. It performs no writes and grants no access to a draft.
func (s *Store) AgentPrepareSubmission(ctx context.Context, token []byte, target AgentTarget, revisionID string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePin, false)
		if err != nil {
			return Draft{}, err
		}
		d, err := agentActionDraft(ctx, tx, p.ID, g.userID, revisionID)
		if err != nil {
			return Draft{}, err
		}
		if err := checkNewProposal(ctx, tx, p, d); err != nil {
			return Draft{}, err
		}
		return d, nil
	})
}

// AgentSubmitDraft submits the exact current draft without advancing the live page.
func (s *Store) AgentSubmitDraft(ctx context.Context, token []byte, target AgentTarget, revisionID string, firstPublication bool) (Proposal, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Proposal, error) {
		lock := pagePin
		if firstPublication {
			// Serialize the page-wide precondition with submissions and decisions.
			lock = pagePublish
		}
		p, g, err := lockAgentAction(ctx, tx, token, target, lock, true)
		if errors.Is(err, ErrAgentApproval) || (err == nil && !g.allowSubmit) {
			return Proposal{}, ErrAgentSubmission
		}
		if err != nil {
			return Proposal{}, err
		}
		if firstPublication && !p.IsUnpublished() {
			return Proposal{}, ErrFirstPublicationConflict
		}
		d, err := agentActionDraft(ctx, tx, p.ID, g.userID, revisionID)
		if err != nil {
			return Proposal{}, err
		}
		if firstPublication {
			return submitFirstPublication(ctx, tx, p, d)
		}
		return submitDraft(ctx, tx, p, d, true)
	})
}

func (s *Store) AgentApproveProposal(ctx context.Context, token []byte, target AgentTarget, proposalID, candidateID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := lockCommunityNames(ctx, tx); err != nil {
			return err
		}
		p, g, err := lockAgentAction(ctx, tx, token, target, pagePublish, true)
		if err != nil {
			return err
		}
		return approvalError(decideProposal(ctx, tx, p, proposalID, candidateID, g.userID, true))
	})
}

func approvalError(err error) error {
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		return ErrAgentApproval
	}
	return err
}
