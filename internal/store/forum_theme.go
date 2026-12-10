package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const forumThemeSchemaVersion = 39

const forumThemeCSS = `:root { color-scheme: dark; background: #101010; color: #e5e4db; }`

func darkForumIndex(index string) string {
	return strings.Replace(index, "<main>", "<style>"+forumThemeCSS+"</style>\n<main>", 1)
}

// Only upgrade the original, system-authored Forum starter. The digest pins
// its index independently of later changes to the starter generator.
func legacyForumStarter(files map[string]string) bool {
	const indexSHA256 = "1f18bd9c6254d64a271c9107ef2369d48ce2c0fe82adc60716a9066eb8b69c7a"
	return len(files) == 3 && files["cave-starter.css"] != "" && files["cave-starter.js"] != "" &&
		fmt.Sprintf("%x", sha256.Sum256([]byte(files["index.html"]))) == indexSHA256
}

func migrateForumTheme(ctx context.Context, tx *sql.Tx) error {
	var pageID, liveID string
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT p.id::text, p.live_id::text, r.files
		FROM pages p JOIN revisions r ON r.page_id=p.id AND r.id=p.live_id
		WHERE p.kind='shared' AND p.slug=$1 AND r.author_id IS NULL FOR UPDATE OF p`, ForumSlug).Scan(&pageID, &liveID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var files map[string]string
	if err := json.Unmarshal(raw, &files); err != nil {
		return err
	}
	if !legacyForumStarter(files) {
		return nil
	}
	files["index.html"] = darkForumIndex(files["index.html"])
	body, err := encodeFiles(files)
	if err != nil {
		return err
	}
	var next string
	if err := tx.QueryRowContext(ctx, `INSERT INTO revisions (page_id,files) VALUES ($1,$2::jsonb) RETURNING id::text`, pageID, string(body)).Scan(&next); err != nil {
		return err
	}
	if err := cloneRevisionImages(ctx, tx, pageID, liveID, next); err != nil {
		return err
	}
	return publish(ctx, tx, pageID, liveID, next)
}
