package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrAgentTargetRequired  = errors.New("this pairing requires a page target")
	ErrAgentTargetForbidden = errors.New("this page is not available to this pairing")
)

// AgentTarget identifies the exact page of a draft action. Only page-scoped
// grants may omit it. The draft owner is always derived from the grant.
type AgentTarget struct{ PageID string }

type AgentDraftScope struct {
	Page              Page // Only identity, kind and routing fields are populated.
	OwnerID           string
	ExpiresAt         *time.Time
	CommunityScope    bool
	CanCreateSubpages bool
	CanApprove        bool
	CanSubmit         bool
}

const agentGrantFrom = ` FROM agent_connections c JOIN pages p ON p.id=c.page_id JOIN users u ON u.id=c.user_id`
const activeAgentGrant = ` WHERE c.token_hash=$1 AND (c.expires_at IS NULL OR c.expires_at > clock_timestamp()) AND ` + agentAnchorPermission

// AgentScope reports the target and current capabilities without touching drafts.
func (s *Store) AgentScope(ctx context.Context, token []byte, target AgentTarget) (AgentDraftScope, error) {
	var scope AgentDraftScope
	var g agentGrant
	var admin bool
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(t.id::text, ''),
		CASE WHEN t.kind='unpublished' THEN 'shared' ELSE COALESCE(t.kind, '') END, COALESCE(t.slug, ''),
		COALESCE(t.parent_id::text, ''), COALESCE(t.community_id::text, ''), COALESCE(t.unpublished_owner_id::text, ''),
		COALESCE((SELECT slug FROM pages WHERE id=t.community_id), ''), COALESCE(t.public_slug,''),
		COALESCE((SELECT public_slug FROM pages WHERE id=t.community_id), ''), c.user_id, c.expires_at,
		c.page_id, c.community_scope, c.allow_create_subpage, c.allow_approve, c.allow_submit, `+agentAdmin+agentGrantFrom+`
		LEFT JOIN pages t ON t.id=COALESCE(NULLIF($2, '')::uuid, CASE WHEN NOT c.community_scope THEN c.page_id END)`+activeAgentGrant,
		token, target.PageID).
		Scan(&scope.Page.ID, &scope.Page.Kind, &scope.Page.Slug, &scope.Page.ParentID, &scope.Page.CommunityID, &scope.Page.UnpublishedOwnerID,
			&scope.Page.CommunitySlug, &scope.Page.PublicSlug, &scope.Page.CommunityPublicSlug,
			&g.userID, &scope.ExpiresAt, &g.pageID, &g.communityScope, &g.allowCreateSubpage, &g.allowApprove, &g.allowSubmit, &admin)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentDraftScope{}, ErrForbidden
	}
	if err != nil {
		return AgentDraftScope{}, err
	}
	if _, err := g.targetPageID(target); err != nil {
		return AgentDraftScope{}, err
	}
	if err := g.checkTargetPage(scope.Page); err != nil {
		return AgentDraftScope{}, err
	}
	scope.OwnerID = g.userID
	scope.CommunityScope = g.communityScope
	scope.CanCreateSubpages = g.communityScope && g.allowCreateSubpage && admin && !scope.Page.IsUnpublished()
	scope.CanApprove = admin && g.allowsReviewOn(scope.Page)
	scope.CanSubmit = g.allowSubmit && scope.CanApprove
	return scope, nil
}

type agentGrant struct {
	pageID, userID, id string
	communityScope     bool
	allowCreateSubpage bool
	allowApprove       bool
	allowSubmit        bool
}

// The target must already be in scope. Exact-page grants cannot perform first publication.
func (g agentGrant) allowsReviewOn(p Page) bool {
	return g.allowApprove && (g.communityScope || !p.IsUnpublished())
}

func (g agentGrant) targetPageID(target AgentTarget) (string, error) {
	if g.communityScope {
		if target.PageID == "" {
			return "", ErrAgentTargetRequired
		}
		return target.PageID, nil
	}
	if target.PageID != "" && target.PageID != g.pageID {
		return "", ErrAgentTargetForbidden
	}
	return g.pageID, nil
}

func (g agentGrant) checkTargetPage(p Page) error {
	if p.IsUnpublished() && !p.MayEdit(g.userID) {
		return ErrAgentTargetForbidden
	}
	if g.communityScope {
		if !p.IsCommunity() || p.RootID() != g.pageID {
			return ErrAgentTargetForbidden
		}
	} else if p.ID != g.pageID {
		return ErrAgentTargetForbidden
	}
	return nil
}

func readAgentGrant(ctx context.Context, tx *sql.Tx, token []byte, lock string) (agentGrant, error) {
	var g agentGrant
	err := tx.QueryRowContext(ctx, `SELECT c.page_id, c.user_id, c.id, c.community_scope, c.allow_create_subpage,
		c.allow_approve, c.allow_submit`+agentGrantFrom+activeAgentGrant+lock, token).
		Scan(&g.pageID, &g.userID, &g.id, &g.communityScope, &g.allowCreateSubpage, &g.allowApprove, &g.allowSubmit)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrForbidden
	}
	return g, err
}

func lockActiveAgentUser(ctx context.Context, tx *sql.Tx, userID string) error {
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT approved AND NOT suspended FROM users WHERE id = $1 FOR SHARE`, userID).Scan(&active); err != nil {
		return lookupError(err)
	}
	if !active {
		return ErrForbidden
	}
	return nil
}

// Call only after locking and validating the exact page. This also supports
// community operations that require a reviewer role but no approval grant.
func lockAgentGrant(ctx context.Context, tx *sql.Tx, token []byte, g agentGrant) error {
	if err := lockActiveAgentUser(ctx, tx, g.userID); err != nil {
		return err
	}
	locked, err := readAgentGrant(ctx, tx, token, " FOR UPDATE OF c")
	if err != nil {
		return err
	}
	if locked != g {
		return ErrForbidden
	}
	return checkAgent(ctx, tx, token)
}

// Match the order used by page/rebase and suspension writes: page, account,
// then credential. Read the grant first, but authorize the locked grant last.
func lockAgentAction(ctx context.Context, tx *sql.Tx, token []byte, target AgentTarget, pageLock string, review bool) (Page, agentGrant, error) {
	g, err := readAgentGrant(ctx, tx, token, "")
	if err != nil {
		return Page{}, g, err
	}
	if review && !g.allowApprove {
		return Page{}, g, ErrAgentApproval
	}
	pageID, err := g.targetPageID(target)
	if err != nil {
		return Page{}, g, err
	}
	var p Page
	if review {
		p, err = reviewerPage(ctx, tx, pageID, g.userID, pageLock)
		err = approvalError(err)
	} else {
		p, err = participantPage(ctx, tx, pageID, g.userID, pageLock)
		if g.communityScope && (errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden)) {
			err = ErrAgentTargetForbidden
		}
	}
	if err != nil {
		return Page{}, g, err
	}
	if err := g.checkTargetPage(p); err != nil {
		if review {
			// Do not distinguish someone else's hidden page from a missing one.
			return Page{}, g, ErrAgentApproval
		}
		return Page{}, g, err
	}
	if review && !g.allowsReviewOn(p) {
		return Page{}, g, ErrAgentApproval
	}
	return p, g, lockAgentGrant(ctx, tx, token, g)
}
