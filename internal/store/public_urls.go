package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const publicURLSchemaVersion = 50

var schemaV50 = []string{
	`ALTER TABLE pages ADD COLUMN public_slug text CHECK (public_slug <> '')`,
	`CREATE UNIQUE INDEX pages_public_slug ON pages (public_slug) WHERE public_slug IS NOT NULL`,
}

// Migrate only the Ancient Library's existing public tree. Keep the original
// preview slugs and bookmarks intact, and leave all unpublished rows alone.
func migrateLibraryURLs(ctx context.Context, tx *sql.Tx) error {
	const libraryID = "2072efee-c8f5-4451-a21e-65b0054de7e7"
	var rootID string
	err := tx.QueryRowContext(ctx, `SELECT id::text FROM pages WHERE id=$1 AND slug='community-zjxtn7'
		AND parent_id IS NULL AND kind='shared'`, libraryID).Scan(&rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Reserve the requested English name without taking an existing route or
	// preventing startup on a database where that name is already in use.
	if _, err := assignPublicSlug(ctx, tx, Page{ID: rootID, Title: "Ancient Library"}); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id::text, slug, title FROM pages WHERE community_id=$1 AND kind='shared'
		ORDER BY parent_id, lower(title), id`, rootID)
	if err != nil {
		return err
	}
	children, err := collect(rows, func(row scanner) (Page, error) {
		var child Page
		err := row.Scan(&child.ID, &child.Slug, &child.Title)
		return child, err
	})
	if err != nil {
		return err
	}
	for _, child := range children {
		if _, err := assignPublicSlug(ctx, tx, child); err != nil {
			return err
		}
	}
	return nil
}

// The app and preview slugs share the legacy app URL namespace. Callers
// assigning either slug hold lockCommunityNames before taking the page lock.
func slugUsed(ctx context.Context, tx *sql.Tx, slug string) (bool, error) {
	var used bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pages WHERE slug=$1 OR public_slug=$1)`, slug).Scan(&used)
	return used, err
}

func assignPublicSlug(ctx context.Context, tx *sql.Tx, p Page) (Page, error) {
	base := p.RequestedURLSlug
	if base == "" {
		base = titleSlug(p.Title)
	}
	for n := 1; ; n++ {
		slug := base
		if n > 1 {
			slug += "-" + strconv.Itoa(n)
		}
		if slug == p.Slug {
			return p, nil
		}
		used, err := slugUsed(ctx, tx, slug)
		if err != nil {
			return Page{}, err
		}
		if used || personalSlug.MatchString(slug) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE pages SET public_slug=$2 WHERE id=$1`, p.ID, slug); err != nil {
			return Page{}, err
		}
		p.PublicSlug = slug
		return p, nil
	}
}

func titleSlug(title string) string {
	nonLatin := func(s string) bool {
		return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) })
	}
	first, second, bilingual := strings.Cut(title, " · ")
	if bilingual {
		switch {
		case !nonLatin(first) && nonLatin(second) && communitySlug(first) != "":
			title = first
		case nonLatin(first) && !nonLatin(second) && communitySlug(second) != "":
			title = second
		}
	}
	if !nonLatin(title) {
		if slug := communitySlug(title); slug != "" {
			return slug
		}
		return "page"
	}
	// Keep letters, numbers and combining marks in titles without a separate
	// Latin form. The web layer encodes the result as one URL segment.
	slug := make([]rune, 0, 48)
	for _, r := range norm.NFKC.String(strings.ToLower(title)) {
		if len(slug) == cap(slug) {
			break
		}
		word := len(slug) > 0 && slug[len(slug)-1] != '-'
		switch {
		case unicode.IsLetter(r), unicode.IsNumber(r), word && unicode.IsMark(r):
			slug = append(slug, r)
		case word:
			slug = append(slug, '-')
		}
	}
	if name := strings.TrimRight(string(slug), "-"); name != "" {
		return name
	}
	return "page"
}
