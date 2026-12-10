package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"

	"github.com/OxQuasar/cave/internal/draft"
)

const projectUISchemaVersion = 33

// Advance only live starter-based communities. Existing revisions, pinned
// proposals and private edits stay intact; the ordinary stale-draft rebase applies.
func migrateProjectUI(ctx context.Context, tx *sql.Tx) error {
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cave_schema_migrations WHERE version=$1)`, projectUISchemaVersion).Scan(&applied); err != nil || applied {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.id::text, p.live_id::text, r.files FROM pages p JOIN revisions r ON r.page_id=p.id AND r.id=p.live_id
		WHERE p.kind='shared' AND p.slug<>$1`, ForumSlug)
	if err != nil {
		return err
	}
	type snapshot struct {
		page, revision string
		raw            []byte
	}
	pages, err := collect(rows, func(row scanner) (snapshot, error) {
		var s snapshot
		err := row.Scan(&s.page, &s.revision, &s.raw)
		return s, err
	})
	if err != nil {
		return err
	}
	for _, p := range pages {
		var files map[string]string
		if err := json.Unmarshal(p.raw, &files); err != nil {
			return err
		}
		changed, err := draft.UpgradeProjects(files)
		if err != nil {
			// Leave the live revision intact if the extra files exceed its budget.
			slog.Warn("project controls still need a page edit", "page", p.page, "error", err)
			continue
		}
		if !changed {
			continue
		}
		body, err := encodeFiles(files)
		if err != nil {
			return err
		}
		var next string
		if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id,files) VALUES ($1,$2::jsonb) RETURNING id::text`, p.page, string(body)).Scan(&next); err != nil {
			return err
		}
		if err := cloneRevisionImages(ctx, tx, p.page, p.revision, next); err != nil {
			return err
		}
		if err := publish(ctx, tx, p.page, p.revision, next); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cave_schema_migrations(version) VALUES ($1)`, projectUISchemaVersion)
	return err
}
