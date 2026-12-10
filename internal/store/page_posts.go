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

// PostBoard resolves custom definitions from the published revision only.
func (s *Store) PostBoard(ctx context.Context, p Page, key string) (postboard.Board, error) {
	return postBoard(ctx, s.db, p, key)
}

func postBoard(ctx context.Context, q queryer, p Page, key string) (postboard.Board, error) {
	if !postboard.ValidName(key) || p.PublicRevisionID() == "" {
		return postboard.Board{}, ErrNotFound
	}
	switch key {
	case postboard.Projects:
		if p.HasProjectBoard() {
			return postboard.Builtin(key), nil
		}
	case postboard.Forum:
		if p.Kind == "shared" && p.Slug == ForumSlug {
			return postboard.Builtin(key), nil
		}
	default:
		var raw string
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(files->>$3, '{}') FROM revisions WHERE page_id=$1 AND id=$2`,
			p.ID, p.PublicRevisionID(), postboard.Manifest).Scan(&raw); err != nil {
			return postboard.Board{}, lookupError(err)
		}
		boards, err := postboard.Parse(raw)
		if err != nil {
			return postboard.Board{}, err
		}
		if b, ok := boards[key]; ok {
			return b, nil
		}
	}
	return postboard.Board{}, ErrNotFound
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
		c, err = b.Normalize(key, c)
		if err != nil {
			return "", ErrInvalidPost
		}
		switch key {
		case postboard.Projects:
			project, err := insertProject(ctx, tx, Project{PageID: p.ID, AuthorID: userID, Title: c.Title, Description: c.Body, Needs: c.Fields["needs"], Contact: c.Fields["contact"]})
			return project.ID, err
		case postboard.Forum:
			return insertForumPost(ctx, tx, p.ID, userID, c.Title, c.Body)
		default:
			// Bound new open-ended boards without changing the existing board policies.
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
		}
	})
}

// OwnPostSummary lets the trusted confirmation show the actual post rather
// than text provided by the page. The delete independently rechecks ownership.
func (s *Store) OwnPostSummary(ctx context.Context, p Page, key, postID, userID string) (string, error) {
	if _, err := s.PostBoard(ctx, p, key); err != nil {
		return "", err
	}
	var summary string
	var err error
	switch key {
	case postboard.Projects:
		err = s.db.QueryRowContext(ctx, `SELECT title FROM projects WHERE page_id=$1 AND id=$2 AND author_id=$3`, p.ID, postID, userID).Scan(&summary)
	case postboard.Forum:
		err = s.db.QueryRowContext(ctx, `SELECT title FROM forum_posts WHERE page_id=$1 AND id=$2 AND author_id=$3`, p.ID, postID, userID).Scan(&summary)
	default:
		err = s.db.QueryRowContext(ctx, `SELECT left(COALESCE(content->>'title',content->>'body'),160) FROM page_posts
			WHERE page_id=$1 AND id=$2 AND author_id=$3 AND board=$4 AND content <> '{}'::jsonb`, p.ID, postID, userID, key).Scan(&summary)
	}
	return summary, lookupError(err)
}

// DeletePagePost is author-only even for page owners and admins. Custom post
// tombstones retain only metadata so deletion cannot reset the posting quota.
func (s *Store) DeletePagePost(ctx context.Context, pageID, key, postID, userID string) error {
	if !postboard.ValidName(key) {
		return ErrNotFound
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		p, err := permittedPage(ctx, tx, pageID, userID, pagePin, `p.kind IN ('personal','shared') AND EXISTS (
			SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended)`)
		if err != nil {
			return err
		}
		var result sql.Result
		switch key {
		case postboard.Projects:
			if !p.HasProjectBoard() {
				return ErrNotFound
			}
			result, err = tx.ExecContext(ctx, `DELETE FROM projects WHERE page_id=$1 AND id=$2 AND author_id=$3`, p.ID, postID, userID)
		case postboard.Forum:
			if p.Kind != "shared" || p.Slug != ForumSlug {
				return ErrNotFound
			}
			return deleteForumPost(ctx, tx, p.ID, postID, userID)
		default:
			result, err = tx.ExecContext(ctx, `UPDATE page_posts SET hidden=true, content='{}'::jsonb
				WHERE page_id=$1 AND id=$2 AND author_id=$3 AND board=$4 AND content <> '{}'::jsonb`, p.ID, postID, userID, key)
		}
		return changed(result, err, ErrNotFound)
	})
}

func (s *Store) ModeratePagePosts(ctx context.Context, p Page, userID string) (bool, error) {
	if p.Kind == "personal" {
		return p.OwnerID == userID, nil
	}
	return s.IsAdmin(ctx, p.ID, userID)
}

func (s *Store) ManagedPagePosts(ctx context.Context, pageID, userID string, moderator bool, limit, offset int) ([]ManagedPagePost, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT post.id::text, post.content, post.created_at, u.id::text, u.alias, post.board
		FROM page_posts post JOIN users u ON u.id=post.author_id
		WHERE post.page_id=$1 AND NOT post.hidden AND ($3 OR post.author_id=$2)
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
		return err
	}
	post.Alias, post.CreatedAt = author.DisplayAlias(), post.CreatedAt.UTC()
	return json.Unmarshal(raw, &post.Content)
}

func (s *Store) HidePagePost(ctx context.Context, pageID, key, postID, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		p, err := scanPage(tx.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages p WHERE p.id=$1`+pagePin, pageID))
		if err != nil {
			return err
		}
		if key == postboard.Projects || key == postboard.Forum || !postboard.ValidName(key) || (p.Kind != "shared" && p.Kind != "personal") {
			return ErrNotFound
		}
		result, err := tx.ExecContext(ctx, `UPDATE page_posts post SET hidden=true
			WHERE id=$1 AND page_id=$2 AND board=$3 AND NOT hidden AND EXISTS (
			SELECT 1 FROM users u WHERE u.id=$4 AND u.approved AND NOT u.suspended AND
			($4=post.author_id OR $4=NULLIF($5,'')::uuid OR EXISTS(SELECT 1 FROM page_admins a WHERE a.page_id=$2 AND a.user_id=$4)))`,
			postID, p.ID, key, userID, p.OwnerID)
		return changed(result, err, ErrNotFound)
	})
}
