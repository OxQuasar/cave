package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

type SubpageSpec struct {
	Name    string
	URLSlug string // Optional base for the public app URL, separate from the title.
}

var (
	ErrInvalidSubpageURLSlug = errors.New("invalid subpage URL name")
	subpageURLSlug           = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

func validSubpageURLSlug(slug string) bool {
	return slug == "" || (len(slug) <= 48 && subpageURLSlug.MatchString(slug) && !personalSlug.MatchString(slug))
}

// CommunitySubpage resolves an exact key inside its root. Callers must
// authorize access to an unpublished result before exposing it.
func (s *Store) CommunitySubpage(ctx context.Context, rootSlug, pageSlug string) (Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p
		JOIN pages root ON root.id=p.community_id AND root.kind='shared'
		WHERE (root.slug=$1 OR root.public_slug=$1) AND (p.slug=$2 OR (p.kind='shared' AND p.public_slug=$2))
		AND `+communityPageKind, rootSlug, pageSlug))
}

func (s *Store) ChildPages(ctx context.Context, parentID string) ([]Page, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pageColumns+` FROM pages p
		WHERE p.parent_id=$1 AND p.kind='shared' ORDER BY lower(p.title), p.slug`, parentID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPage)
}

// PublishedCommunityPages returns public navigation targets, never draft heads
// or unpublished seeds. Child and ancestor queries still drive the visible Index.
func (s *Store) PublishedCommunityPages(ctx context.Context, rootID string) ([]Page, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pageColumns+` FROM pages p
		WHERE (p.id=$1 OR p.community_id=$1) AND p.kind='shared' AND p.live_id IS NOT NULL
		AND EXISTS (SELECT 1 FROM pages root WHERE root.id=$1 AND root.kind='shared' AND root.parent_id IS NULL)`, rootID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPage)
}

type UnpublishedChild struct {
	ID, Title, ProposalID string // ProposalID is set only while awaiting review.
}

const unpublishedChildrenWithProposal = `SELECT p.id::text, p.title, COALESCE(pr.id::text, '') FROM pages p
	LEFT JOIN proposals pr ON pr.page_id=p.id AND pr.author_id=p.unpublished_owner_id
		AND pr.status='pending' AND pr.removed_at IS NULL
	WHERE p.parent_id=$1 AND p.kind='unpublished'`

// OwnUnpublishedChildren is for the exact parent's trusted draft editor.
func (s *Store) OwnUnpublishedChildren(ctx context.Context, parentID, ownerID string) ([]UnpublishedChild, error) {
	return s.unpublishedChildren(ctx, unpublishedChildrenWithProposal+`
		AND p.unpublished_owner_id=$2 AND EXISTS (
			SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended)`, parentID, ownerID)
}

// PendingUnpublishedChildren is for the exact parent's proposals page. Recheck
// the current root role in the same statement that reads the hidden metadata.
func (s *Store) PendingUnpublishedChildren(ctx context.Context, parentID, reviewerID string) ([]UnpublishedChild, error) {
	return s.unpublishedChildren(ctx, unpublishedChildrenWithProposal+`
		AND pr.id IS NOT NULL AND EXISTS (SELECT 1 FROM page_admins a JOIN users u ON u.id=a.user_id
			WHERE `+adminOfPage+` AND u.id=$2 AND u.approved AND NOT u.suspended)`, parentID, reviewerID)
}

func (s *Store) unpublishedChildren(ctx context.Context, query, parentID, userID string) ([]UnpublishedChild, error) {
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY lower(p.title), p.id`, parentID, userID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (UnpublishedChild, error) {
		var child UnpublishedChild
		return child, row.Scan(&child.ID, &child.Title, &child.ProposalID)
	})
}

// PageAncestors returns the path from the community root to the immediate parent.
func (s *Store) PageAncestors(ctx context.Context, page Page) ([]Page, error) {
	if !page.IsSubpage() {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE ancestors(id, parent_id, depth) AS (
		SELECT id, parent_id, 1 FROM pages WHERE id=$1 AND kind='shared'
		UNION ALL
		SELECT p.id, p.parent_id, a.depth+1 FROM ancestors a JOIN pages p ON p.id=a.parent_id WHERE p.kind='shared'
	) SELECT `+pageColumns+` FROM ancestors a JOIN pages p ON p.id=a.id ORDER BY a.depth DESC`, page.ParentID)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanPage)
}

// CreateSubpage seeds an independent shared page. It inherits authority by
// reference to the root, not by copying members or granting a new admin role.
func (s *Store) CreateSubpage(ctx context.Context, parentID, adminID string, spec SubpageSpec, files map[string]string) (Page, error) {
	if !validSubpageURLSlug(spec.URLSlug) {
		return Page{}, ErrInvalidSubpageURLSlug
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (Page, error) {
		if err := lockCommunityNames(ctx, tx); err != nil {
			return Page{}, err
		}
		parent, err := reviewerPage(ctx, tx, parentID, adminID, pagePin)
		if err != nil {
			return Page{}, err
		}
		if parent.IsUnpublished() {
			return Page{}, ErrNotFound
		}
		// Only public siblings reserve browser names. First approval does
		// not compete for names; it promotes an independently created page.
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pages
			WHERE parent_id=$1 AND kind='shared' AND lower(title)=lower($2))`, parent.ID, spec.Name).Scan(&taken); err != nil {
			return Page{}, err
		}
		if taken {
			return Page{}, ErrConflict
		}
		return createSubpage(ctx, tx, parent, spec, "", files)
	})
}

type AgentSubpageReceipt struct {
	Page         Page
	DraftOwnerID string
}

// AgentCreateSubpage creates or replays a private child using the community
// grant's owner. The server supplies the seed files; they aren't retry inputs.
func (s *Store) AgentCreateSubpage(ctx context.Context, token []byte, requestID, parentID string, spec SubpageSpec, files map[string]string) (AgentSubpageReceipt, error) {
	if !validSubpageURLSlug(spec.URLSlug) {
		return AgentSubpageReceipt{}, ErrInvalidSubpageURLSlug
	}
	spec.Name = strings.Join(strings.Fields(spec.Name), " ")
	return transact(ctx, s.db, func(tx *sql.Tx) (AgentSubpageReceipt, error) {
		g, err := readAgentGrant(ctx, tx, token, "")
		if err != nil {
			return AgentSubpageReceipt{}, err
		}
		if !g.communityScope || !g.allowCreateSubpage {
			return AgentSubpageReceipt{}, ErrAgentTargetForbidden
		}
		// Private names are enforced by the owner-scoped index. Lock the
		// root/parent, user and grant before consulting the receipt.
		parent, err := reviewerPage(ctx, tx, parentID, g.userID, pagePin)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) {
			return AgentSubpageReceipt{}, ErrAgentTargetForbidden
		}
		if err != nil {
			return AgentSubpageReceipt{}, err
		}
		if err := g.checkTargetPage(parent); err != nil {
			return AgentSubpageReceipt{}, err
		}
		if err := lockAgentGrant(ctx, tx, token, g); err != nil {
			return AgentSubpageReceipt{}, err
		}
		if parent.IsUnpublished() {
			return AgentSubpageReceipt{}, ErrAgentTargetForbidden
		}

		var childID, originalName string
		err = tx.QueryRowContext(ctx, `SELECT child_id::text, name FROM agent_subpage_requests
			WHERE connection_id=$1 AND request_id=$2`, g.id, requestID).Scan(&childID, &originalName)
		switch {
		case err == nil:
			child, err := scanPage(tx.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.id=$1`, childID))
			if err != nil {
				return AgentSubpageReceipt{}, err
			}
			if child.ParentID != parent.ID || originalName != spec.Name || child.RequestedURLSlug != spec.URLSlug {
				return AgentSubpageReceipt{}, ErrConflict
			}
			return AgentSubpageReceipt{child, g.userID}, nil
		case !errors.Is(err, sql.ErrNoRows):
			return AgentSubpageReceipt{}, lookupError(err)
		}
		child, err := createSubpage(ctx, tx, parent, spec, g.userID, files)
		if err != nil {
			return AgentSubpageReceipt{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_subpage_requests (connection_id, request_id, child_id, name)
			VALUES ($1,$2,$3,$4)`, g.id, requestID, child.ID, spec.Name)
		return AgentSubpageReceipt{child, g.userID}, err
	})
}

// The caller has authorized creation and pinned the parent. Public callers
// also hold the name lock and have checked for existing public siblings.
func createSubpage(ctx context.Context, tx *sql.Tx, parent Page, spec SubpageSpec, unpublishedOwnerID string, files map[string]string) (Page, error) {
	slug, kind := "", "unpublished"
	if unpublishedOwnerID == "" {
		var err error
		slug, err = freeSlug(ctx, tx, spec.Name)
		if err != nil {
			return Page{}, err
		}
		kind = "shared"
	}
	// freeSlug collapses separator runs and adds any suffix after a single
	// hyphen. It can never allocate a slug with the agent-- prefix.
	page, err := scanPage(tx.QueryRowContext(ctx, `INSERT INTO pages AS p (slug, title, kind, live_id, parent_id, community_id, unpublished_owner_id, requested_url_slug)
		VALUES (COALESCE(NULLIF($1,''), 'agent--' || gen_random_uuid()::text), $2, $3, gen_random_uuid(), $4, $5, NULLIF($6,'')::uuid, $7)
		RETURNING `+pageColumns, slug, spec.Name, kind, parent.ID, parent.RootID(), unpublishedOwnerID, spec.URLSlug))
	if hasSQLState(err, "23505") {
		return Page{}, ErrConflict
	}
	if err != nil {
		return Page{}, err
	}
	if unpublishedOwnerID == "" {
		page, err = assignPublicSlug(ctx, tx, page)
		if err != nil {
			return Page{}, err
		}
	}
	return page, seedRevision(ctx, tx, page.ID, page.LiveID, files)
}
