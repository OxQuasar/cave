package web

import (
	"database/sql"
	"maps"
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/store"
)

// The published Forum starter before it had a theme. Keep the exact bytes so
// the migration test covers its production match criterion.
const legacyForumIndex = `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Forum</title>
<link rel="stylesheet" href="./cave-starter.css"><main><h1>Forum</h1><p>The shared page for Cave's public discussion forum.</p></main><section class="cave-starter-part"><h2 data-cave-label="forum">Forum posts</h2><button type="button" data-cave-action="forum">Post or browse discussions</button><div data-cave-list="forum-posts"></div></section><script src="./.cave/data.js"></script><script src="./cave-starter.js"></script></html>
`

func TestForumThemeMigrationPostgreSQL(t *testing.T) {
	for _, tt := range []struct {
		name, index string
		upgrade     bool
	}{
		{"stock", legacyForumIndex, true},
		{"customized", strings.Replace(legacyForumIndex, "<h1>Forum</h1>", "<h1>Custom forum</h1>", 1), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const darkBackground = "background: #101010"
			ctx, st := openWebTestStore(t)
			if err := st.Seed(ctx, ""); err != nil {
				t.Fatal(err)
			}
			getForum := func() (store.Page, store.Revision) {
				t.Helper()
				p, err := st.GetPageBySlug(ctx, store.ForumSlug)
				if err != nil {
					t.Fatal(err)
				}
				r, err := st.Revision(ctx, p.ID, p.LiveID)
				if err != nil {
					t.Fatal(err)
				}
				return p, r
			}
			p, seeded := getForum()
			if !strings.Contains(seeded.Files["index.html"], darkBackground) {
				t.Fatal("new Forum should start dark")
			}
			db := ctx.Value(fixtureDBKey{}).(*sql.DB)
			if _, err := db.ExecContext(ctx, `UPDATE revisions SET files=jsonb_set(files,'{index.html}',to_jsonb($2::text)) WHERE id=$1`, p.LiveID, tt.index); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `DELETE FROM cave_schema_migrations WHERE version=39`); err != nil {
				t.Fatal(err)
			}
			_, before := getForum()
			if err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			live, after := getForum()
			if tt.upgrade {
				if live.LiveID == p.LiveID || !strings.Contains(after.Files["index.html"], darkBackground) {
					t.Fatal("stock Forum should get a new dark revision")
				}
				for name, body := range before.Files {
					if name != "index.html" && after.Files[name] != body {
						t.Fatalf("theme upgrade changed %s", name)
					}
				}
			} else if live.LiveID != p.LiveID || !maps.Equal(before.Files, after.Files) {
				t.Fatal("theme upgrade changed a customized Forum")
			}
			old, err := st.Revision(ctx, p.ID, p.LiveID)
			if err != nil || !maps.Equal(old.Files, before.Files) {
				t.Fatalf("old revision changed: %v", err)
			}
			if err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if rerun, _ := getForum(); rerun.LiveID != live.LiveID {
				t.Fatal("migration was not idempotent")
			}
		})
	}
}
