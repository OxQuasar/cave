package store

import (
	"context"
	"database/sql"
	"time"
)

type ProposalComment struct {
	ID, Body string
	Author   Profile
	Created  time.Time
}

const proposalCommentRows = `SELECT c.id::text, c.body, author.id::text, author.alias, c.created_at
	FROM proposal_comments c JOIN users author ON author.id=c.author_id
	JOIN proposals pr ON pr.id=c.proposal_id JOIN pages p ON p.id=pr.page_id
	WHERE ` + communityPageKind + ` AND p.id=$1 AND pr.id=$2 AND pr.removed_at IS NULL AND NOT c.hidden`

// ProposalComments lists discussion on a public proposal.
func (s *Store) ProposalComments(ctx context.Context, pageID, proposalID string, limit, offset int) ([]ProposalComment, error) {
	return s.ProposalCommentsForViewer(ctx, pageID, proposalID, "", limit, offset)
}

func (s *Store) ProposalCommentsForViewer(ctx context.Context, pageID, proposalID, userID string, limit, offset int) ([]ProposalComment, error) {
	return s.proposalComments(ctx, proposalCommentRows+` AND `+proposalViewer("$5"), pageID, proposalID, limit, offset, userID)
}

func (s *Store) proposalComments(ctx context.Context, query string, args ...any) ([]ProposalComment, error) {
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY c.created_at DESC, c.id DESC LIMIT $3 OFFSET $4`, args...)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (ProposalComment, error) {
		var c ProposalComment
		err := row.Scan(&c.ID, &c.Body, &c.Author.ID, &c.Author.Alias, &c.Created)
		return c, err
	})
}

// ProposalLiked requires caller authorization for the proposal surface.
func (s *Store) ProposalLiked(ctx context.Context, proposalID, userID string) (bool, error) {
	var liked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM proposal_likes l JOIN proposals p ON p.id=l.proposal_id
		WHERE l.proposal_id=$1 AND l.user_id=$2 AND p.removed_at IS NULL)`, proposalID, userID).Scan(&liked)
	return liked, lookupError(err)
}

// Keep discussion scoped to the requested active shared page, including after
// a decision. Pin the page so that deletion is ordered before or after writes.
func (s *Store) writeProposalDiscussion(ctx context.Context, pageID, proposalID, userID string, moderate bool, write func(*sql.Tx) error) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var err error
		if moderate {
			_, err = reviewerPage(ctx, tx, pageID, userID, pagePublish)
		} else {
			// A hidden page's discussion relies on the root role; hold the
			// same locks as review so a demotion cannot race a write.
			if err := lockPageAuthority(ctx, tx, pageID, pagePin); err != nil {
				return err
			}
			_, err = permittedPage(ctx, tx, pageID, userID, pageRead, communityPageKind+` AND EXISTS (
				SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended AND `+proposalVisibility+`)`)
		}
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT true FROM proposals WHERE page_id=$1 AND id=$2 AND removed_at IS NULL`, pageID, proposalID).Scan(&exists); err != nil {
			return lookupError(err)
		}
		return write(tx)
	})
}

func (s *Store) SetProposalLike(ctx context.Context, pageID, proposalID, userID string, like bool) error {
	return s.writeProposalDiscussion(ctx, pageID, proposalID, userID, false, func(tx *sql.Tx) error {
		if like {
			_, err := tx.ExecContext(ctx, `INSERT INTO proposal_likes (proposal_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, proposalID, userID)
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM proposal_likes WHERE proposal_id=$1 AND user_id=$2`, proposalID, userID)
		return err
	})
}

func (s *Store) AddProposalComment(ctx context.Context, pageID, proposalID, authorID, body string) error {
	return s.writeProposalDiscussion(ctx, pageID, proposalID, authorID, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO proposal_comments (proposal_id, author_id, body) VALUES ($1, $2, $3)`, proposalID, authorID, body)
		return err
	})
}

func (s *Store) HideProposalComment(ctx context.Context, pageID, proposalID, commentID, adminID string) error {
	return s.writeProposalDiscussion(ctx, pageID, proposalID, adminID, true, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE proposal_comments SET hidden=true WHERE id=$1 AND proposal_id=$2 AND NOT hidden`, commentID, proposalID)
		return changed(result, err, ErrNotFound)
	})
}
