package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrAgentApproval = errors.New("this pairing cannot approve this proposal")

// AgentSaveDraft checkpoints the exact head, without submitting or publishing.
func (s *Store) AgentSaveDraft(ctx context.Context, token []byte, revisionID string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, g, err := lockAgentAction(ctx, tx, token, pagePublish, false)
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
func (s *Store) AgentPrepareSubmission(ctx context.Context, token []byte, revisionID string) (Draft, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (Draft, error) {
		p, userID, _, err := agentPage(ctx, tx, token)
		if err != nil {
			return Draft{}, err
		}
		d, err := agentActionDraft(ctx, tx, p.ID, userID, revisionID)
		if err != nil {
			return Draft{}, err
		}
		if err := checkNewProposal(ctx, tx, p, d); err != nil {
			return Draft{}, err
		}
		return d, nil
	})
}

func (s *Store) AgentApproveProposal(ctx context.Context, token []byte, proposalID, candidateID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, g, err := lockAgentAction(ctx, tx, token, pagePublish, true)
		if err != nil {
			return err
		}
		return approvalError(decideProposal(ctx, tx, g.pageID, proposalID, candidateID, g.userID, true))
	})
}

func approvalError(err error) error {
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		return ErrAgentApproval
	}
	return err
}
