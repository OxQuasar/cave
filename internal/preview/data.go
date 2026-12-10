package preview

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/OxQuasar/cave/internal/link"
	"github.com/OxQuasar/cave/internal/postboard"
	"github.com/OxQuasar/cave/internal/store"
)

//go:embed data.js
var dataClient string

const (
	dataPath         = ".cave/data/"
	defaultDataLimit = 25
	maxDataLimit     = 50
	maxDataOffset    = 10_000
)

// Only explicitly named public datasets are served. The page comes from the
// live slug or verified grant, never from a dataset argument or app session.
func (s *Server) serveData(w http.ResponseWriter, r *http.Request, page store.Page, pageID, dataset, manifest string) {
	var list func(context.Context, store.Page, int, int) (any, bool, error)
	switch dataset {
	case "members":
		list = s.listMembers
	case "page":
		list = s.listPage
	case "projects":
		list = s.listProjects
	case "bookmarks":
		list = s.listBookmarks
	case "forum-posts":
		list = s.listForumPosts
	default:
		key, ok := strings.CutPrefix(dataset, "posts/")
		if !ok || !postboard.ValidName(key) {
			respondError(w, r, http.StatusNotFound)
			return
		}
		list = func(ctx context.Context, p store.Page, limit, offset int) (any, bool, error) {
			items, more, err := s.listPagePosts(ctx, p, key, limit, offset)
			if errors.Is(err, store.ErrNotFound) && manifest != "" {
				if boards, parseErr := postboard.Parse(manifest); parseErr == nil {
					if _, ok := boards[key]; ok {
						return []store.PagePost{}, false, nil
					}
				}
			}
			return items, more, err
		}
	}
	limit, offset, ok := dataPagination(r.URL.RawQuery)
	if !ok {
		respondError(w, r, http.StatusBadRequest)
		return
	}
	if page.ID == "" { // Private preview: the grant gave us the ID, not current page metadata.
		var err error
		page, err = s.source.GetPage(r.Context(), pageID)
		if err != nil {
			respondSourceError(w, r, err)
			return
		}
	}
	// The grant has already authorized this draft. Personal profile data is
	// public even before a homepage has been published.
	if page.ID != pageID || (page.Kind != "personal" && page.Kind != "shared") {
		respondError(w, r, http.StatusNotFound)
		return
	}
	// A verified canvas may distinguish an unavailable public dataset from a
	// transport failure (e.g. to use a declared draft-only board).
	w.Header().Set("Access-Control-Allow-Origin", "*")
	items, more, err := list(r.Context(), page, limit, offset)
	if err != nil {
		respondSourceError(w, r, err)
		return
	}
	var next *string
	if more && offset+limit <= maxDataOffset {
		cursor := strconv.Itoa(offset + limit)
		next = &cursor
	}
	body, err := json.Marshal(struct {
		Items      any     `json:"items"`
		NextCursor *string `json:"nextCursor"`
	}{items, next})
	if err != nil {
		respondError(w, r, http.StatusInternalServerError)
		return
	}
	respond(w, r, http.StatusOK, contentType(".json"), string(body))
}

func (s *Server) listMembers(ctx context.Context, page store.Page, limit, offset int) (any, bool, error) {
	if !page.HasProjectBoard() {
		return nil, false, store.ErrNotFound
	}
	members, err := s.source.CommunityMembers(ctx, page.ID, limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	type member struct {
		Alias      string `json:"alias"`
		About      string `json:"about"`
		ProfileURL string `json:"profileURL"`
	}
	items := make([]member, 0, min(len(members), limit))
	for _, m := range members[:min(len(members), limit)] {
		items = append(items, member{m.DisplayAlias(), m.AboutMe, s.appOrigin + "/members/" + url.PathEscape(m.ID)})
	}
	return items, len(members) > limit, nil
}

func (s *Server) listPage(ctx context.Context, page store.Page, _, offset int) (any, bool, error) {
	type metadata struct {
		Kind  string `json:"kind"`
		Title string `json:"title"`
		About string `json:"about"`
		Alias string `json:"alias,omitempty"`
	}
	if offset != 0 {
		return []metadata{}, false, nil
	}
	m := metadata{Kind: page.Kind, Title: page.Title, About: page.About}
	if page.Kind == "personal" {
		p, err := s.source.PublicProfile(ctx, page.OwnerID)
		if err != nil {
			return nil, false, err
		}
		m.Title, m.Alias, m.About = p.DisplayAlias(), p.DisplayAlias(), p.AboutMe
	}
	return []metadata{m}, false, nil
}

func (s *Server) listPagePosts(ctx context.Context, page store.Page, key string, limit, offset int) (any, bool, error) {
	if _, err := s.source.PostBoard(ctx, page, key); err != nil {
		return nil, false, err
	}
	var items []store.PagePost
	switch key {
	case postboard.Projects:
		rows, err := s.source.PublicProjects(ctx, page.ID, limit+1, offset)
		if err != nil {
			return nil, false, err
		}
		for _, p := range rows {
			items = append(items, store.PagePost{ID: p.ID, Alias: p.Alias, CreatedAt: p.CreatedAt.UTC(),
				Content: postboard.Content{Title: p.Title, Body: p.Description,
					Fields: map[string]string{"needs": p.Needs, "contact": projectContactLink(p.Contact)}}})
		}
	case postboard.Forum:
		rows, err := s.source.ForumPosts(ctx, page.ID, "", limit+1, offset)
		if err != nil {
			return nil, false, err
		}
		for _, p := range rows {
			items = append(items, store.PagePost{ID: p.ID, Alias: p.Author.DisplayAlias(), CreatedAt: p.Created.UTC(),
				Content: postboard.Content{Title: p.Title, Body: p.Body}})
		}
	default:
		var err error
		items, err = s.source.PublicPagePosts(ctx, page.ID, key, limit+1, offset)
		if err != nil {
			return nil, false, err
		}
	}
	if items == nil {
		items = []store.PagePost{}
	}
	return items[:min(len(items), limit)], len(items) > limit, nil
}

func projectContactLink(raw string) string {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\\ \t\r\n") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return ""
	}
	if (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" || u.Scheme == "mailto" && u.Opaque != "" && u.RawQuery == "" && !u.ForceQuery && !strings.ContainsAny(raw, "#%") {
		return u.String()
	}
	return ""
}

func (s *Server) listProjects(ctx context.Context, page store.Page, limit, offset int) (any, bool, error) {
	if !page.HasProjectBoard() {
		return nil, false, store.ErrNotFound
	}
	projects, err := s.source.PublicProjects(ctx, page.ID, limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	type project struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Needs       string `json:"needs"`
		ContactURL  string `json:"contactURL"`
		Alias       string `json:"alias,omitempty"`
	}
	items := make([]project, 0, min(len(projects), limit))
	for _, p := range projects[:min(len(projects), limit)] {
		items = append(items, project{p.ID, p.Title, p.Description, p.Needs, projectContactLink(p.Contact), p.Alias})
	}
	return items, len(projects) > limit, nil
}

func (s *Server) listBookmarks(ctx context.Context, page store.Page, limit, offset int) (any, bool, error) {
	if page.Kind != "personal" {
		return nil, false, store.ErrNotFound
	}
	links, err := s.source.PublicBookmarks(ctx, page.OwnerID)
	if err != nil {
		return nil, false, err
	}
	type bookmark struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	start, end := min(offset, len(links)), min(offset+limit, len(links))
	items := make([]bookmark, 0, end-start)
	for _, b := range links[start:end] {
		if u := link.Bookmark(b.URL, false); u != "" {
			items = append(items, bookmark{b.Title, u})
		}
	}
	return items, end < len(links), nil
}

func (s *Server) listForumPosts(ctx context.Context, page store.Page, limit, offset int) (any, bool, error) {
	if page.Kind != "shared" || page.Slug != store.ForumSlug {
		return nil, false, store.ErrNotFound
	}
	posts, err := s.source.ForumPosts(ctx, page.ID, "", limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	type post struct {
		Title    string `json:"title"`
		Body     string `json:"body"`
		URL      string `json:"url"`
		Alias    string `json:"alias"`
		Likes    int64  `json:"likes"`
		Comments int64  `json:"comments"`
	}
	items := make([]post, 0, min(len(posts), limit))
	for _, p := range posts[:min(len(posts), limit)] {
		items = append(items, post{p.Title, p.Body, s.appOrigin + "/forum/" + url.PathEscape(p.ID), p.Author.DisplayAlias(), p.Likes, p.Comments})
	}
	return items, len(posts) > limit, nil
}

func dataPagination(raw string) (limit, offset int, ok bool) {
	if len(raw) > 128 {
		return 0, 0, false
	}
	query, err := url.ParseQuery(raw)
	if err != nil {
		return 0, 0, false
	}
	limit = defaultDataLimit
	for key, values := range query {
		if len(values) != 1 {
			return 0, 0, false
		}
		v, err := strconv.Atoi(values[0])
		if err != nil || strconv.Itoa(v) != values[0] {
			return 0, 0, false
		}
		switch {
		case key == "limit" && v >= 1 && v <= maxDataLimit:
			limit = v
		case key == "cursor" && v >= 0 && v <= maxDataOffset:
			offset = v
		default:
			return 0, 0, false
		}
	}
	return limit, offset, true
}
