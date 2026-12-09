package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/OxQuasar/cave/internal/draft"
)

const pageBodySchemaVersion = 29

// Translate all snapshots atomically, preserving IDs, image references, draft
// bases and pinned proposals. Migrate already holds the schema advisory lock.
func migratePageBodies(ctx context.Context, tx *sql.Tx) error {
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cave_schema_migrations WHERE version=$1)`, pageBodySchemaVersion).Scan(&applied); err != nil || applied {
		return err
	}
	var after string
	for {
		rows, err := tx.QueryContext(ctx, `SELECT r.id::text, p.kind, p.slug, r.files FROM revisions r JOIN pages p ON p.id=r.page_id
			WHERE ($1='' OR r.id > NULLIF($1,'')::uuid) ORDER BY r.id LIMIT 16`, after)
		if err != nil {
			return err
		}
		type snapshot struct {
			id, kind, slug string
			body           []byte
		}
		batch, err := collect(rows, func(row scanner) (snapshot, error) {
			var r snapshot
			err := row.Scan(&r.id, &r.kind, &r.slug, &r.body)
			return r, err
		})
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, r := range batch {
			after = r.id
			if r.kind == "deleted" {
				continue
			}
			var files map[string]string
			if err := json.Unmarshal(r.body, &files); err != nil {
				return err
			}
			if err := draft.UpgradeBody(files, bodyKind(r.kind, r.slug)); err != nil {
				return fmt.Errorf("upgrade page revision %s: %w", r.id, err)
			}
			body, err := json.Marshal(files)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE revisions SET files=$2::jsonb WHERE id=$1`, r.id, body); err != nil {
				return err
			}
		}
	}
	// In-flight agents checked out the old file contents under the same IDs.
	// Close those turns so they cannot replace a converted body with stale files.
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_events(page_id,user_id,turn_id,kind,revision_id)
		SELECT m.page_id,m.user_id,m.turn_id,'failed',COALESCE(m.edit_base_id,m.revision_id)
		FROM agent_events m WHERE m.kind='message' AND NOT EXISTS (
			SELECT 1 FROM agent_events c WHERE c.page_id=m.page_id AND c.user_id=m.user_id AND c.turn_id=m.turn_id AND c.kind<>'message'
		) ON CONFLICT (page_id,user_id,turn_id,kind) DO NOTHING`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO cave_schema_migrations(version) VALUES ($1)`, pageBodySchemaVersion)
	return err
}

func bodyKind(kind, slug string) string {
	if kind == "shared" {
		if slug == ForumSlug {
			return "forum"
		}
		return "community"
	}
	return kind
}
