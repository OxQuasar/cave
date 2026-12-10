package store

import (
	"context"
	"database/sql"
	"time"
)

const ForumSlug = "forum"

func seedForum(ctx context.Context, tx *sql.Tx, email string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO pages (slug, title, kind) VALUES ($1, 'Forum', 'system')
		ON CONFLICT (slug) DO NOTHING`, ForumSlug); err != nil {
		return err
	}
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id::text FROM pages WHERE slug = $1 AND kind = 'system'`, ForumSlug).Scan(&id); err != nil {
		return err
	}
	return seedPageAdmin(ctx, tx, id, ForumSlug, email)
}

func (s *Store) IsForumModerator(ctx context.Context, pageID, userID string) (bool, error) {
	return forumModerator(ctx, s.db, pageID, userID)
}

func forumModerator(ctx context.Context, q queryer, pageID, userID string) (bool, error) {
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM page_admins a JOIN pages p ON p.id = a.page_id JOIN users u ON u.id = a.user_id
		WHERE p.id = $1 AND p.kind = 'system' AND p.slug = $3 AND u.id = $2 AND u.approved AND NOT u.suspended
	)`, pageID, userID, ForumSlug).Scan(&allowed)
	return allowed, lookupError(err)
}

type ForumPost struct {
	ID, Title, Body string
	Author          User // Only ID and alias are selected, never email.
	Created         time.Time
	Likes, Comments int64
	Liked           bool
}

type ForumComment struct {
	ID, Body string
	Author   User
	Created  time.Time
}

const forumPostQuery = `SELECT p.id::text, p.title, p.body, u.id::text, u.alias, p.created_at,
	(SELECT count(*) FROM forum_likes WHERE post_id = p.id),
	(SELECT count(*) FROM forum_comments WHERE post_id = p.id AND NOT hidden),
	EXISTS (SELECT 1 FROM forum_likes WHERE post_id = p.id AND user_id = NULLIF($2, '')::uuid)
	FROM forum_posts p JOIN users u ON u.id = p.author_id WHERE p.page_id = $1 AND NOT p.hidden`

func scanForumPost(row scanner) (ForumPost, error) {
	var p ForumPost
	err := row.Scan(&p.ID, &p.Title, &p.Body, &p.Author.ID, &p.Author.Alias, &p.Created, &p.Likes, &p.Comments, &p.Liked)
	return p, lookupError(err)
}

func (s *Store) ForumPosts(ctx context.Context, pageID, viewer string, limit, offset int) ([]ForumPost, error) {
	rows, err := s.db.QueryContext(ctx, forumPostQuery+` ORDER BY p.created_at DESC, p.id DESC LIMIT $3 OFFSET $4`, pageID, viewer, limit, offset)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanForumPost)
}

func (s *Store) ForumPost(ctx context.Context, pageID, viewer, postID string) (ForumPost, error) {
	return scanForumPost(s.db.QueryRowContext(ctx, forumPostQuery+` AND p.id = $3`, pageID, viewer, postID))
}

func (s *Store) ForumComments(ctx context.Context, pageID, postID string, limit, offset int) ([]ForumComment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id::text, c.body, u.id::text, u.alias, c.created_at
		FROM forum_comments c JOIN users u ON u.id = c.author_id JOIN forum_posts p ON p.id = c.post_id
		WHERE p.page_id = $1 AND p.id = $2 AND NOT p.hidden AND NOT c.hidden
		ORDER BY c.created_at DESC, c.id DESC LIMIT $3 OFFSET $4`, pageID, postID, limit, offset)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, func(row scanner) (ForumComment, error) {
		var c ForumComment
		err := row.Scan(&c.ID, &c.Body, &c.Author.ID, &c.Author.Alias, &c.Created)
		return c, err
	})
}

func (s *Store) AddForumPost(ctx context.Context, pageID, userID, title, body string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `INSERT INTO forum_posts (page_id, author_id, title, body)
		VALUES ($1, $2, $3, $4) RETURNING id::text`, pageID, userID, title, body).Scan(&id)
	return id, lookupError(err)
}

// Lock the visible post until the reply or reaction commits. A concurrent hide
// is ordered before or after the write, never between its check and mutation.
func lockVisibleForumPost(ctx context.Context, tx *sql.Tx, pageID, postID string) error {
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM forum_posts WHERE id = $1 AND page_id = $2 AND NOT hidden FOR SHARE`, postID, pageID).Scan(&found)
	return lookupError(err)
}

func (s *Store) writeVisibleForumPost(ctx context.Context, pageID, postID string, write func(*sql.Tx) error) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := lockVisibleForumPost(ctx, tx, pageID, postID); err != nil {
			return err
		}
		return write(tx)
	})
}

func (s *Store) AddForumComment(ctx context.Context, pageID, postID, userID, body string) error {
	return s.writeVisibleForumPost(ctx, pageID, postID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO forum_comments (post_id, author_id, body) VALUES ($1, $2, $3)`, postID, userID, body)
		return err
	})
}

func (s *Store) SetForumLike(ctx context.Context, pageID, postID, userID string, like bool) error {
	return s.writeVisibleForumPost(ctx, pageID, postID, func(tx *sql.Tx) error {
		if like {
			_, err := tx.ExecContext(ctx, `INSERT INTO forum_likes (post_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, postID, userID)
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM forum_likes WHERE post_id = $1 AND user_id = $2`, postID, userID)
		return err
	})
}

// DeleteForumPost only removes a post belonging to the signed-in author.
func (s *Store) DeleteForumPost(ctx context.Context, pageID, postID, authorID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// Lock the parent before removing children: replies and likes take a
		// shared lock on the same row, so none can slip in during deletion.
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id::text FROM forum_posts
			WHERE page_id = $1 AND id = $2 AND author_id = $3 FOR UPDATE`, pageID, postID, authorID).Scan(&id)
		if err != nil {
			return lookupError(err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM forum_comments WHERE post_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM forum_likes WHERE post_id = $1`, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM forum_posts WHERE id = $1`, id)
		return err
	})
}

func (s *Store) moderateForum(ctx context.Context, pageID, userID string, write func(*sql.Tx) error) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		allowed, err := forumModerator(ctx, tx, pageID, userID)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
		return write(tx)
	})
}

func (s *Store) HideForumPost(ctx context.Context, pageID, postID, moderatorID string) error {
	return s.moderateForum(ctx, pageID, moderatorID, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE forum_posts SET hidden = true WHERE id = $1 AND page_id = $2 AND NOT hidden`, postID, pageID)
		return changed(result, err, ErrNotFound)
	})
}

func (s *Store) HideForumComment(ctx context.Context, pageID, postID, commentID, moderatorID string) error {
	return s.moderateForum(ctx, pageID, moderatorID, func(tx *sql.Tx) error {
		if err := lockVisibleForumPost(ctx, tx, pageID, postID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE forum_comments SET hidden = true WHERE id = $1 AND post_id = $2 AND NOT hidden`, commentID, postID)
		return changed(result, err, ErrNotFound)
	})
}
