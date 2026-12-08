package store

import (
	"context"
	"database/sql"
	"errors"
)

const BookmarkLimit = 200

var ErrBookmarkLimit = errors.New("bookmark limit reached")

type Bookmark struct {
	ID         int64
	URL, Title string
	Public     bool
}

const bookmarkColumns = `b.id, b.url, b.title, b.public`

func scanBookmark(row scanner) (Bookmark, error) {
	var b Bookmark
	err := row.Scan(&b.ID, &b.URL, &b.Title, &b.Public)
	return b, lookupError(err)
}

func (s *Store) Bookmarks(ctx context.Context, userID string) ([]Bookmark, error) {
	return s.listBookmarks(ctx, userID, false)
}

// PublicBookmarks never returns private links, even to the profile's owner.
func (s *Store) PublicBookmarks(ctx context.Context, userID string) ([]Bookmark, error) {
	return s.listBookmarks(ctx, userID, true)
}

func (s *Store) listBookmarks(ctx context.Context, userID string, publicOnly bool) ([]Bookmark, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+bookmarkColumns+` FROM bookmarks b
		JOIN users u ON u.id = b.user_id WHERE u.id = $1 AND u.approved AND (NOT $2 OR b.public)
		ORDER BY b.id DESC LIMIT $3`, userID, publicOnly, BookmarkLimit)
	if err != nil {
		return nil, lookupError(err)
	}
	return collect(rows, scanBookmark)
}

func (s *Store) AddBookmark(ctx context.Context, userID string, b Bookmark) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// Serialize additions by owner so simultaneous requests cannot skip the cap.
		var approved bool
		if err := tx.QueryRowContext(ctx, `SELECT approved FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&approved); err != nil {
			return lookupError(err)
		}
		if !approved {
			return ErrForbidden
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO bookmarks (user_id, url, title, public)
			SELECT $1, $2, $3, $4 WHERE (SELECT count(*) FROM bookmarks WHERE user_id = $1) < $5`, userID, b.URL, b.Title, b.Public, BookmarkLimit)
		return changed(result, err, ErrBookmarkLimit)
	})
}

func (s *Store) EditBookmark(ctx context.Context, userID string, b Bookmark) error {
	result, err := s.db.ExecContext(ctx, `UPDATE bookmarks SET url = $3, title = $4, public = $5 WHERE id = $1 AND user_id = $2`, b.ID, userID, b.URL, b.Title, b.Public)
	return changed(result, err, ErrNotFound)
}

func (s *Store) RemoveBookmark(ctx context.Context, userID string, id int64) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM bookmarks WHERE id = $1 AND user_id = $2`, id, userID)
	return changed(result, err, ErrNotFound)
}
