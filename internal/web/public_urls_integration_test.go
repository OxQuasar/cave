package web

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLibraryPublicURLMigrationPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	const rootID = "2072efee-c8f5-4451-a21e-65b0054de7e7"
	const oldRoot, newRoot = "/shared/community-zjxtn7", "/shared/ancient-library"
	const oldKey = "agent--fixture-chapter"
	chapter := url.PathEscape("易傳序")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// In this disposable schema, reproduce v49 with published and private
	// children sharing a title. The migration must only touch the public one.
	if _, err := tx.ExecContext(ctx, `ALTER TABLE pages DROP COLUMN public_slug, DROP COLUMN requested_url_slug;
		DELETE FROM cave_schema_migrations WHERE version IN (50, 51)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `WITH root AS (
		INSERT INTO pages (id, slug, title, kind, live_id) VALUES ($1, 'community-zjxtn7', '古書館', 'shared', gen_random_uuid())
		RETURNING id, live_id
	), others AS (
		INSERT INTO pages (slug, title, kind, live_id, parent_id, community_id)
		SELECT s.slug, s.title, 'shared', gen_random_uuid(), s.parent_id, s.parent_id
		FROM (VALUES ($2::text, '易傳序', $1::uuid), ('other-work', 'Other work', NULL::uuid)) AS s(slug, title, parent_id)
		RETURNING id, live_id
	)
	INSERT INTO revisions (id, page_id, files)
	SELECT live_id, id, '{"index.html":"<h1>Original</h1>"}'::jsonb FROM root
	UNION ALL SELECT live_id, id, '{"index.html":"<h1>Original</h1>"}'::jsonb FROM others`, rootID, oldKey); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `WITH owner AS (
		INSERT INTO users (email) VALUES ('hidden-owner@migration.test') RETURNING id
	), p AS (
		INSERT INTO pages (slug, title, kind, live_id, parent_id, community_id, unpublished_owner_id)
		SELECT 'agent--fixture-hidden', '易傳序', 'unpublished', gen_random_uuid(), $1, $1, id FROM owner RETURNING id, live_id
	)
	INSERT INTO revisions (id, page_id, files) SELECT live_id, id, '{"index.html":"<h1>Private</h1>"}' FROM p`, rootID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var pin string
	if err := db.QueryRowContext(ctx, `SELECT live_id FROM pages WHERE slug=$1`, oldKey).Scan(&pin); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const origin, previewOrigin = "https://cave.example", "https://preview.example"
	h := New(st, Config{AppURL: origin, PreviewURL: previewOrigin})
	get := func(path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", origin+path, nil))
		if w.Code != want {
			t.Fatalf("GET %s: %d, want %d", path, w.Code, want)
		}
		return w
	}
	canonical := newRoot + "/p/" + chapter
	if dst := get(oldRoot+"?lang=en", 308).Header().Get("Location"); dst != newRoot+"?lang=en" {
		t.Fatalf("unexpected root redirect: %q", dst)
	}
	legacy := oldRoot + "/p/" + oldKey
	if dst := get(legacy+"?view=published", 308).Header().Get("Location"); dst != canonical+"?view=published" {
		t.Fatalf("unexpected chapter redirect: %q", dst)
	}
	body := get(newRoot, 200).Body.String()
	_, after, ok := strings.Cut(body, `data-cave-public-links>`)
	registry, _, end := strings.Cut(after, `</script>`)
	if !ok || !end {
		t.Fatal("missing trusted link registry")
	}
	var links publicCommunityLinks
	if err := json.Unmarshal([]byte(registry), &links); err != nil {
		t.Fatalf("invalid trusted link registry: %v", err)
	}
	legacyReadable := oldRoot + "/p/" + chapter
	if links.PreviewOrigin != previewOrigin || len(links.Paths) != 6 || links.Paths[legacy] != canonical ||
		links.Paths[newRoot+"/p/"+oldKey] != canonical || links.Paths[oldRoot] != newRoot || links.Paths[canonical] != canonical || links.Paths[newRoot] != newRoot ||
		links.Paths[legacyReadable] != canonical || len(links.Previews) != 2 || links.Previews[oldKey] != pin {
		t.Fatalf("registry should contain only this community's public paths, aliases and pins: %+v", links)
	}
	for _, expected := range []string{`data-cave-legacy-paths="` + legacy + ` ` + newRoot + `/p/` + oldKey + ` ` + legacyReadable + `"`, `data-cave-page-link href="` + canonical + `"`} {
		if !strings.Contains(body, expected) {
			t.Fatalf("public root did not render %s", expected)
		}
	}
	if !strings.Contains(get(canonical, 200).Body.String(), previewOrigin+"/live/"+oldKey+"/"+pin+"/") {
		t.Fatal("canonical URL changed the exact preview key or pin")
	}
	get(newRoot+"/p/agent--fixture-hidden", 404)
	get(newRoot+"/p/"+chapter+"-2", 404)
	get("/shared/other-work", 200)
}
