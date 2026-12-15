package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/OxQuasar/cave/internal/postboard"
)

const customPostHourlyLimit = 30

var (
	ErrInvalidPost = errors.New("invalid post")
	ErrPostLimit   = errors.New("posting limit reached")
)

type PagePost struct {
	postboard.Content
	ID        string    `json:"id"`
	Alias     string    `json:"alias"`
	CreatedAt time.Time `json:"createdAt"`
}

type ManagedPagePost struct {
	PagePost
	Board string
}

// PostBoard resolves board definitions from the published revision only.
func (s *Store) PostBoard(ctx context.Context, p Page, key string) (postboard.Board, error) {
	return postBoard(ctx, s.db, p, key)
}

func postBoard(ctx context.Context, q queryer, p Page, key string) (postboard.Board, error) {
	if p.PublicRevisionID() == "" {
		return postboard.Board{}, ErrNotFound
	}
	return revisionPostBoard(ctx, q, p.ID, p.PublicRevisionID(), key)
}

func revisionPostBoard(ctx context.Context, q queryer, pageID, revision, key string) (postboard.Board, error) {
	if !postboard.ValidBoardName(key) {
		return postboard.Board{}, ErrNotFound
	}
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(files->>$3, '{}') FROM revisions WHERE page_id=$1 AND id=$2`,
		pageID, revision, postboard.Manifest).Scan(&raw); err != nil {
		return postboard.Board{}, lookupError(err)
	}
	boards, err := postboard.Parse(raw)
	if err != nil {
		return postboard.Board{}, err
	}
	if b, ok := boards[key]; ok {
		return b, nil
	}
	return postboard.Board{}, ErrNotFound
}

// DraftPostBoard verifies the editor owns this exact draft head before exposing
// its schema for simulation. It never grants permission to write live data.
func (s *Store) DraftPostBoard(ctx context.Context, p Page, key, revision, userID string) (postboard.Board, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM drafts d JOIN pages p ON p.id=d.page_id
		JOIN users u ON u.id=d.user_id AND u.approved AND NOT u.suspended
		WHERE d.page_id=$1 AND d.user_id=$2 AND d.head_id=$3 AND `+draftPageOwnership+`)`, p.ID, userID, revision).Scan(&ok)
	if err != nil {
		return postboard.Board{}, lookupError(err)
	}
	if !ok {
		return postboard.Board{}, ErrForbidden
	}
	return revisionPostBoard(ctx, s.db, p.ID, revision, key)
}

// PublicPagePosts never returns hidden posts, account emails, or posts from
// another page. The preview/management handlers resolve the board first.
func (s *Store) PublicPagePosts(ctx context.Context, pageID, key string, limit, offset int) ([]PagePost, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT post.id::text, post.content, post.created_at, u.id::text, u.alias
		FROM page_posts post JOIN users u ON u.id=post.author_id JOIN pages p ON p.id=post.page_id
		WHERE post.page_id=$1 AND post.board=$2 AND NOT post.hidden AND p.kind IN ('personal','shared')
		ORDER BY post.created_at DESC, post.id DESC LIMIT $3 OFFSET $4`, pageID, key, limit, offset)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (PagePost, error) {
		var post PagePost
		err := scanPagePost(row, &post)
		return post, err
	})
}

// AddPagePost pins the published definition through the write. A confirmation
// for a prior revision cannot accept a different policy or destination.
func (s *Store) AddPagePost(ctx context.Context, pageID, userID, key, revision string, c postboard.Content) (string, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (string, error) {
		p, err := permittedPage(ctx, tx, pageID, userID, pagePin, `p.kind IN ('personal','shared') AND EXISTS (
			SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended)`)
		if err != nil {
			return "", err
		}
		if p.PublicRevisionID() != revision || revision == "" {
			return "", ErrConflict
		}
		b, err := postBoard(ctx, tx, p, key)
		if err != nil {
			return "", err
		}
		c, err = b.Normalize(c)
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(902108, hashtext($1))`, userID); err != nil {
			return "", err
		}
		var over bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM page_posts
			WHERE author_id=$1 AND created_at >= statement_timestamp()-interval '1 hour' OFFSET $2)`, userID, customPostHourlyLimit-1).Scan(&over); err != nil {
			return "", err
		}
		if over {
			return "", ErrPostLimit
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return "", err
		}
		var id string
		err = tx.QueryRowContext(ctx, `INSERT INTO page_posts (page_id, board, author_id, content)
			VALUES ($1,$2,$3,$4::jsonb) RETURNING id::text`, p.ID, key, userID, string(raw)).Scan(&id)
		return id, lookupError(err)
	})
}

func (s *Store) ModeratePagePosts(ctx context.Context, p Page, userID string) (bool, error) {
	if p.IsUnpublished() {
		return false, ErrNotFound
	}
	if p.Kind == "personal" {
		return p.OwnerID == userID, nil
	}
	return s.IsAdmin(ctx, p.ID, userID)
}

func (s *Store) ManagedPagePosts(ctx context.Context, pageID, userID string, moderator bool, limit, offset int) ([]ManagedPagePost, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT post.id::text, post.content, post.created_at, u.id::text, u.alias, post.board
		FROM page_posts post JOIN users u ON u.id=post.author_id JOIN pages p ON p.id=post.page_id
		WHERE post.page_id=$1 AND p.kind IN ('personal','shared') AND NOT post.hidden AND ($3 OR post.author_id=$2)
		ORDER BY post.created_at DESC, post.id DESC LIMIT $4 OFFSET $5`, pageID, userID, moderator, limit, offset)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (ManagedPagePost, error) {
		var post ManagedPagePost
		err := scanPagePost(row, &post.PagePost, &post.Board)
		return post, err
	})
}

func scanPagePost(row scanner, post *PagePost, more ...any) error {
	var raw []byte
	var author Profile
	if err := row.Scan(append([]any{&post.ID, &raw, &post.CreatedAt, &author.ID, &author.Alias}, more...)...); err != nil {
		return lookupError(err)
	}
	post.Alias, post.CreatedAt = author.DisplayAlias(), post.CreatedAt.UTC()
	return json.Unmarshal(raw, &post.Content)
}

func (s *Store) HidePagePost(ctx context.Context, pageID, key, postID, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := lockPageAuthority(ctx, tx, pageID, pagePin); err != nil {
			return err
		}
		p, err := scanPage(tx.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.id=$1`, pageID))
		if err != nil {
			return err
		}
		if !postboard.ValidBoardName(key) || p.IsUnpublished() || (p.Kind != "shared" && p.Kind != "personal") {
			return ErrNotFound
		}
		result, err := tx.ExecContext(ctx, `UPDATE page_posts post SET hidden=true
			WHERE id=$1 AND page_id=$2 AND board=$3 AND NOT hidden AND EXISTS (
			SELECT 1 FROM users u WHERE u.id=$4 AND u.approved AND NOT u.suspended AND
			($4=post.author_id OR $4=NULLIF($5,'')::uuid OR EXISTS(SELECT 1 FROM page_admins a WHERE a.page_id=$6 AND a.user_id=$4)))`,
			postID, p.ID, key, userID, p.OwnerID, p.RootID())
		return changed(result, err, ErrNotFound)
	})
}
