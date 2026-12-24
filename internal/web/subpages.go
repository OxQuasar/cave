package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) loadSubpageNavigation(ctx context.Context, v *boardView) error {
	ancestors, err := a.store.PageAncestors(ctx, v.Page)
	if err != nil {
		return err
	}
	children, err := a.store.ChildPages(ctx, v.Page.ID)
	if err != nil {
		return err
	}
	v.Ancestors, v.Children = communityLinks(ancestors), communityLinks(children)
	return nil
}

func communityLinks(pages []store.Page) []communityLink {
	links := make([]communityLink, 0, len(pages))
	for _, p := range pages {
		path := pagePath(p)
		oldRoot, newRoot := sharedPath(p.RootSlug()), sharedPath(p.RootURLSlug())
		var legacy []string
		if p.IsSubpage() {
			key := "/p/" + url.PathEscape(p.Slug)
			if old := oldRoot + key; old != path {
				legacy = append(legacy, old)
			}
			// A child created after the root URL changed had the new root
			// and an opaque key in its private creation receipt.
			if old := newRoot + key; oldRoot != newRoot && old != path {
				legacy = append(legacy, old)
			}
			if oldRoot != newRoot && p.URLSlug() != p.Slug {
				legacy = append(legacy, oldRoot+"/p/"+url.PathEscape(p.URLSlug()))
			}
		} else if oldRoot != path {
			legacy = append(legacy, oldRoot)
		}
		links = append(links, communityLink{Title: p.Title, Path: path, About: p.About, LegacyPaths: strings.Join(legacy, " ")})
	}
	return links
}

func (a *app) createSubpage(w http.ResponseWriter, r *http.Request, u store.User) {
	parent, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	if parent.IsUnpublished() {
		a.fail(w, r, u, store.ErrNotFound, "/directory")
		return
	}
	back, lang := pagePath(parent)+"?panel=admin", requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["name"]) != 1 || !validCommunityName(communityName(r.PostForm.Get("name"))) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Enter a subpage name of 1–60 characters.", "请输入 1 至 60 个字符的子页面名称。"), back)
		return
	}
	urlNameHelp := lang.T("Enter up to 48 lowercase English letters or digits, separated by single hyphens, or leave the URL name blank.", "网址名称请使用最多 48 个英文小写字母或数字，词间用单个连字符分隔，也可留空。")
	if len(r.PostForm["url_slug"]) > 1 {
		a.problem(w, r, http.StatusBadRequest, u, urlNameHelp, back)
		return
	}
	spec := store.SubpageSpec{Name: communityName(r.PostForm.Get("name")), URLSlug: r.PostForm.Get("url_slug")}
	files, err := communityFiles(spec.Name, lang)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	var child store.Page
	err = a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
		var err error
		child, err = a.store.CreateSubpage(r.Context(), parent.ID, u.ID, spec, files)
		return err
	})
	switch {
	case errors.Is(err, store.ErrInvalidSubpageURLSlug):
		a.problem(w, r, http.StatusBadRequest, u, urlNameHelp, back)
	case errors.Is(err, store.ErrConflict):
		a.problem(w, r, http.StatusConflict, u, lang.T("A subpage with this name already exists here.", "这里已有同名子页面。"), back)
	case err != nil:
		a.fail(w, r, u, err, back)
	default:
		http.Redirect(w, r, pagePath(child), http.StatusSeeOther)
	}
}
