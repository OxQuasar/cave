package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/OxQuasar/cave/internal/postboard"
)

type PostCommand struct {
	Action  string            `json:"action"`
	ID      string            `json:"id,omitempty"`
	Content postboard.Content `json:"content,omitempty"`
}

func (c PostCommand) Valid() bool {
	switch c.Action {
	case "publish":
		return c.ID == ""
	case "edit", "delete", "hide":
		return c.ID != ""
	}
	return false
}

type PostPermissions struct {
	Edit   bool `json:"edit"`
	Delete bool `json:"delete"`
	Hide   bool `json:"hide"`
}

type PostAccess struct {
	CanPublish bool                       `json:"canPublish"`
	Items      map[string]PostPermissions `json:"items"`
}

func postModerator(ctx context.Context, q queryer, p Page, userID string) (bool, error) {
	if p.Kind == "personal" {
		return p.OwnerID == userID, nil
	}
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM page_admins WHERE page_id=$1 AND user_id=$2)`, p.RootID(), userID).Scan(&ok)
	return ok, err
}

func (s *Store) PostAccess(ctx context.Context, p Page, key, userID string, ids []string) (PostAccess, error) {
	access := PostAccess{CanPublish: userID != "", Items: make(map[string]PostPermissions)}
	if _, err := s.PostBoard(ctx, p, key); err != nil {
		return access, err
	}
	if userID == "" || len(ids) == 0 {
		return access, nil
	}
	moderator, err := postModerator(ctx, s.db, p, userID)
	if err != nil {
		return access, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id::text, author_id::text FROM page_posts
		WHERE page_id=$1 AND board=$2 AND NOT hidden AND id = ANY($3::text[]::uuid[])`, p.ID, key, ids)
	if err != nil {
		return access, lookupError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, author string
		if err := rows.Scan(&id, &author); err != nil {
			return access, err
		}
		own := author == userID
		access.Items[id] = PostPermissions{Edit: own, Delete: own, Hide: moderator}
	}
	return access, rows.Err()
}

type PostTarget struct {
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Alias     string    `json:"alias"`
	CreatedAt time.Time `json:"createdAt"`
}

// checkPostCommand supplies the actual target and normalized payload for the
// trusted confirmation. At commit it runs again under the page lock.
func checkPostCommand(ctx context.Context, q queryer, p Page, b postboard.Board, key, userID string, c PostCommand) (PostCommand, *PostTarget, error) {
	if !c.Valid() {
		return c, nil, ErrInvalidPost
	}
	var target *PostTarget
	if c.Action != "publish" {
		var author string
		var hidden bool
		target = &PostTarget{}
		if err := q.QueryRowContext(ctx, `SELECT post.author_id::text, post.hidden, COALESCE(post.content->>'title',''),
			left(COALESCE(post.content->>'body',''),240), post.created_at, COALESCE(u.alias,'')
			FROM page_posts post JOIN users u ON u.id=post.author_id
			WHERE post.page_id=$1 AND post.board=$2 AND post.id=$3 AND post.content <> '{}'::jsonb`, p.ID, key, c.ID).
			Scan(&author, &hidden, &target.Title, &target.Body, &target.CreatedAt, &target.Alias); err != nil {
			return c, nil, lookupError(err)
		}
		if c.Action == "hide" {
			moderator, err := postModerator(ctx, q, p, userID)
			if err != nil {
				return c, nil, err
			}
			if !moderator {
				return c, nil, ErrForbidden
			}
		} else if author != userID {
			return c, nil, ErrForbidden
		}
		if hidden && c.Action != "delete" {
			return c, nil, ErrNotFound
		}
		target.Alias = (Profile{ID: author, Alias: target.Alias}).DisplayAlias()
		target.CreatedAt = target.CreatedAt.UTC()
	}
	if c.Action == "edit" || c.Action == "publish" {
		var err error
		c.Content, err = b.Normalize(c.Content)
		if err != nil {
			return c, nil, err
		}
	}
	return c, target, nil
}

func (s *Store) PreparePostCommand(ctx context.Context, p Page, key, userID string, c PostCommand) (postboard.Board, PostCommand, *PostTarget, error) {
	b, err := s.PostBoard(ctx, p, key)
	if err != nil {
		return b, c, nil, err
	}
	c, target, err := checkPostCommand(ctx, s.db, p, b, key, userID, c)
	return b, c, target, err
}

func (s *Store) RunPostCommand(ctx context.Context, pageID, key, userID, revision string, c PostCommand) (string, error) {
	// AddPagePost already locks, authorizes, validates and rate-limits.
	if c.Action == "publish" && c.Valid() {
		return s.AddPagePost(ctx, pageID, userID, key, revision, c.Content)
	}
	return transact(ctx, s.db, func(tx *sql.Tx) (string, error) {
		lock := pagePin
		if c.Action == "hide" {
			if err := lockPageAuthority(ctx, tx, pageID, pagePin); err != nil {
				return "", err
			}
			lock = pageRead
		}
		p, err := permittedPage(ctx, tx, pageID, userID, lock, `p.kind IN ('personal','shared') AND EXISTS (
			SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended)`)
		if err != nil {
			return "", err
		}
		if revision == "" || revision != p.PublicRevisionID() {
			return "", ErrConflict
		}
		b, err := postBoard(ctx, tx, p, key)
		if err != nil {
			return "", err
		}
		c, _, err = checkPostCommand(ctx, tx, p, b, key, userID, c)
		if err != nil {
			return "", err
		}
		var result sql.Result
		switch c.Action {
		case "edit":
			raw, err := json.Marshal(c.Content)
			if err != nil {
				return "", err
			}
			res, err := tx.ExecContext(ctx, `UPDATE page_posts SET content=$5::jsonb
				WHERE page_id=$1 AND id=$2 AND board=$3 AND author_id=$4 AND NOT hidden`, pageID, c.ID, key, userID, string(raw))
			return c.ID, changed(res, err, ErrNotFound)
		case "delete":
			result, err = tx.ExecContext(ctx, `UPDATE page_posts SET hidden=true, content='{}'::jsonb
				WHERE page_id=$1 AND id=$2 AND board=$3 AND author_id=$4 AND content <> '{}'::jsonb`, pageID, c.ID, key, userID)
		case "hide":
			result, err = tx.ExecContext(ctx, `UPDATE page_posts SET hidden=true WHERE page_id=$1 AND id=$2 AND board=$3 AND NOT hidden`, pageID, c.ID, key)
		default:
			return "", ErrInvalidPost
		}
		return c.ID, changed(result, err, ErrNotFound)
	})
}
