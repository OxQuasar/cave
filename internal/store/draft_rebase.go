package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/OxQuasar/cave/internal/draft"
)

var (
	ErrMergeResolution = errors.New("resolve every conflicting file")
	ErrMergeSize       = errors.New("merged draft does not fit the file rules")
)

type DraftMerge struct {
	LiveID    string
	Conflicts []draft.Conflict
}

// RebaseDraft plans or applies a merge, checking the exact draft and live
// revisions on every request. A plan never modifies the draft. Resolutions
// from different versions are not accepted, even if the file paths match.
func (s *Store) RebaseDraft(ctx context.Context, expected Draft, liveID string, apply bool, resolutions map[string]draft.File) (DraftMerge, error) {
	return transact(ctx, s.db, func(tx *sql.Tx) (DraftMerge, error) {
		p, err := permittedPage(ctx, tx, expected.PageID, expected.UserID, pagePin, `p.kind='shared' AND EXISTS (SELECT 1 FROM users u WHERE u.id=$2 AND u.approved AND NOT u.suspended)`)
		if err != nil {
			return DraftMerge{}, err
		}
		if p.LiveID != liveID || expected.BaseID == liveID {
			return DraftMerge{}, ErrConflict
		}
		// Serialize with suspension before locking the draft (suspension also
		// revokes paired agents, which may be waiting for that draft lock).
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT approved AND NOT suspended FROM users WHERE id=$1 FOR SHARE`, expected.UserID).Scan(&active); err != nil {
			return DraftMerge{}, lookupError(err)
		}
		if !active {
			return DraftMerge{}, ErrForbidden
		}
		d, err := lockDraft(ctx, tx, expected)
		if err != nil {
			return DraftMerge{}, err
		}
		read := func(id string) (map[string]string, error) {
			var raw []byte
			if err := tx.QueryRowContext(ctx, `SELECT files FROM revisions WHERE page_id=$1 AND id=$2`, p.ID, id).Scan(&raw); err != nil {
				return nil, lookupError(err)
			}
			var files map[string]string
			err := json.Unmarshal(raw, &files)
			return files, err
		}
		base, err := read(d.BaseID)
		if err != nil {
			return DraftMerge{}, err
		}
		local, err := read(d.HeadID)
		if err != nil {
			return DraftMerge{}, err
		}
		live, err := read(liveID)
		if err != nil {
			return DraftMerge{}, err
		}
		merged, conflicts := draft.Merge(base, local, live)
		plan := DraftMerge{LiveID: liveID, Conflicts: conflicts}
		if !apply {
			return plan, nil
		}
		if len(resolutions) != len(conflicts) {
			return DraftMerge{}, ErrMergeResolution
		}
		for _, c := range conflicts {
			f, ok := resolutions[c.Path]
			if !ok || !f.Exists && c.Path == "index.html" {
				return DraftMerge{}, ErrMergeResolution
			}
			if f.Exists {
				merged[c.Path] = f.Text
			}
		}
		body, err := encodeFiles(merged)
		if err != nil {
			return DraftMerge{}, ErrMergeSize
		}
		// Image names are immutable and editing never removes an upload.
		// Preserve both sets without copying blobs or granting unrelated images.
		mine, err := revisionImagePaths(ctx, tx, p.ID, d.HeadID)
		if err != nil {
			return DraftMerge{}, err
		}
		latest, err := revisionImagePaths(ctx, tx, p.ID, liveID)
		if err != nil {
			return DraftMerge{}, err
		}
		images := slices.Concat(mine, latest)
		slices.Sort(images)
		images = slices.Compact(images)
		if len(images) > maxDraftImages {
			return DraftMerge{}, ErrImageLimit
		}
		head := liveID
		if !maps.Equal(merged, live) || !slices.Equal(images, latest) {
			if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id,author_id,files) VALUES ($1,$2,$3::jsonb) RETURNING id`, p.ID, d.UserID, string(body)).Scan(&head); err != nil {
				return DraftMerge{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO revision_images (page_id,revision_id,name)
				SELECT DISTINCT $1::uuid,$4::uuid,name FROM revision_images WHERE page_id=$1 AND revision_id IN ($2,$3)`, p.ID, d.HeadID, liveID, head); err != nil {
				return DraftMerge{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE drafts SET base_id=$3,head_id=$4,ai_undo_id=NULL,ai_undo_epoch=ai_undo_epoch+1 WHERE page_id=$1 AND user_id=$2`, p.ID, d.UserID, liveID, head)
		return plan, err
	})
}
