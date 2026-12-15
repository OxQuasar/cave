package store

import (
	"context"
	"encoding/json"
)

// PageSource resolves an authorized export without accepting a revision ID.
// Drafts are scoped to the caller; published exports never fall back to a
// private saved personal revision. Reading source does not write draft state.
func (s *Store) PageSource(ctx context.Context, pageID, userID string, isDraft bool) (string, Revision, error) {
	var slug string
	r := Revision{PageID: pageID}
	var files []byte
	// Like the editor, a missing draft or untouched shared draft follows live.
	err := s.db.QueryRowContext(ctx, `SELECT p.slug, r.id::text, r.files::text
		FROM pages p
		JOIN users u ON u.id=$2 AND u.approved AND NOT u.suspended
		LEFT JOIN drafts d ON d.page_id=p.id AND d.user_id=u.id AND $3
		JOIN revisions r ON r.page_id=p.id AND r.id=CASE
			WHEN $3 THEN CASE WHEN `+communityPageKind+` AND d.base_id=d.head_id THEN p.live_id ELSE COALESCE(d.head_id, p.live_id) END
			WHEN p.kind='shared' THEN p.live_id
			ELSE p.published_id END
		WHERE p.id=$1 AND `+draftPageOwnership+` AND ($3 OR p.kind IN ('personal','shared'))`,
		pageID, userID, isDraft).Scan(&slug, &r.ID, &files)
	if err != nil {
		return "", Revision{}, lookupError(err)
	}
	if err := json.Unmarshal(files, &r.Files); err != nil {
		return "", Revision{}, err
	}
	return slug, r, nil
}
