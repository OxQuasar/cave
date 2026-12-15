package web

import (
	"context"
	"errors"
	"net/http"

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
		links = append(links, communityLink{Title: p.Title, Path: pagePath(p), About: p.About})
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
	name := communityName(r.PostForm.Get("name"))
	files, err := communityFiles(name, lang)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	var child store.Page
	err = a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
		var err error
		child, err = a.store.CreateSubpage(r.Context(), parent.ID, u.ID, name, files)
		return err
	})
	switch {
	case errors.Is(err, store.ErrConflict):
		a.problem(w, r, http.StatusConflict, u, lang.T("A subpage with this name already exists here.", "这里已有同名子页面。"), back)
	case err != nil:
		a.fail(w, r, u, err, back)
	default:
		http.Redirect(w, r, pagePath(child), http.StatusSeeOther)
	}
}
