package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"regexp"
)

const MaxImageBytes = 2 << 20
const maxDraftImages = 20

var ErrImageLimit = errors.New("draft image limit reached")
var imagePath = regexp.MustCompile(`^images/[A-Z2-7]{26}\.(png|jpg|gif)$`)

func ValidImagePath(path string) bool { return imagePath.MatchString(path) }

func (s *Store) UploadDraftImage(ctx context.Context, expected Draft, mime string, body []byte) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		p, err := participantPage(ctx, tx, expected.PageID, expected.UserID, pagePin)
		if err != nil {
			return err
		}
		d, err := lockDraft(ctx, tx, expected)
		if err != nil {
			return err
		}
		if d.BaseID != p.LiveID {
			return ErrConflict
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM revision_images WHERE page_id=$1 AND revision_id=$2`, p.ID, d.HeadID).Scan(&count); err != nil {
			return err
		}
		if count >= maxDraftImages {
			return ErrImageLimit
		}
		ext := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif"}[mime]
		name := "images/" + rand.Text() + "." + ext
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_images (page_id,name,mime,body) VALUES ($1,$2,$3,$4)`, p.ID, name, mime, body); err != nil {
			return err
		}
		var next string
		if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id,author_id,files)
			SELECT page_id,$2,files FROM revisions WHERE page_id=$1 AND id=$3 RETURNING id`, p.ID, d.UserID, d.HeadID).Scan(&next); err != nil {
			return err
		}
		if err := cloneRevisionImages(ctx, tx, p.ID, d.HeadID, next); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO revision_images (page_id,revision_id,name) VALUES ($1,$2,$3)`, p.ID, next, name); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE drafts SET head_id=$3, ai_undo_id=NULL WHERE page_id=$1 AND user_id=$2`, p.ID, d.UserID, next)
		return err
	})
}

func cloneRevisionImages(ctx context.Context, tx *sql.Tx, pageID, from, to string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO revision_images (page_id,revision_id,name)
		SELECT page_id,$3,name FROM revision_images WHERE page_id=$1 AND revision_id=$2`, pageID, from, to)
	return err
}

// RevisionImage reads an immutable image only if it belongs to the given revision.
// The caller must authorize access to that revision first.
func (s *Store) RevisionImage(ctx context.Context, pageID, revisionID, name string) (string, []byte, error) {
	var mime string
	var body []byte
	err := s.db.QueryRowContext(ctx, `SELECT i.mime,i.body FROM revision_images r JOIN page_images i USING (page_id,name)
		WHERE r.page_id=$1 AND r.revision_id=$2 AND r.name=$3`, pageID, revisionID, name).Scan(&mime, &body)
	return mime, body, lookupError(err)
}

func (s *Store) RevisionImagePaths(ctx context.Context, pageID, revisionID string) ([]string, error) {
	return revisionImagePaths(ctx, s.db, pageID, revisionID)
}

func revisionImagePaths(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, pageID, revisionID string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM revision_images WHERE page_id=$1 AND revision_id=$2 ORDER BY name`, pageID, revisionID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(r scanner) (string, error) {
		var name string
		err := r.Scan(&name)
		return name, err
	})
}
