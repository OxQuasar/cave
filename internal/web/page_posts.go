package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) registerPagePosts(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/pages/{pageID}/posts/{board}/access", a.route(false, a.pagePostAccess))
	mux.HandleFunc("POST /api/pages/{pageID}/posts/{board}/{phase}", a.route(true, a.pagePostAction))
	mux.HandleFunc("GET /pages/{pageID}/posts", a.route(true, a.managePagePosts))
	mux.HandleFunc("POST /pages/{pageID}/posts/{board}/{postID}/hide", a.route(true, a.hidePagePost))
}

func pagePostsPath(id string) string { return "/pages/" + id + "/posts" }

func (a *app) postingPage(r *http.Request, u store.User, draft bool) (store.Page, error) {
	id := r.PathValue("pageID")
	if !revisionID(id) {
		return store.Page{}, store.ErrNotFound
	}
	p, err := a.store.GetPage(r.Context(), id)
	if err == nil && ((p.Kind != "personal" && p.Kind != "shared") ||
		(p.IsUnpublished() && (!draft || !u.Approved || !p.MayEdit(u.ID)))) {
		return store.Page{}, store.ErrNotFound
	}
	return p, err
}

func postJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func (a *app) postFailure(w http.ResponseWriter, r *http.Request, err error) {
	lang := requestLanguage(r)
	status, message := http.StatusInternalServerError, lang.T("Cave could not complete this post action.", "Cave 未能完成此帖子操作。")
	switch {
	case errors.Is(err, store.ErrInvalidPost):
		status, message = 400, lang.T("Invalid post action.", "帖子操作无效。")
	case errors.Is(err, store.ErrNotFound):
		status, message = 404, lang.T("This board or post is no longer available.", "此板块或帖子已不可用。")
	case errors.Is(err, store.ErrConflict):
		status, message = 409, lang.T("The published page changed. Reload and try again.", "已发布页面已更新，请刷新后重试。")
	case errors.Is(err, store.ErrPostLimit):
		status, message = 429, lang.T("Posting limit reached. Try again later.", "发帖已达上限，请稍后重试。")
	default:
		a.config.Log.Error("page posting request failed", "error", err)
	}
	postJSON(w, status, map[string]string{"error": message})
}

func (a *app) managePagePosts(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.postingPage(r, u, false)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	moderator, err := a.store.ModeratePagePosts(r.Context(), p, u.ID)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	offset := profileOffset(r)
	posts, err := a.store.ManagedPagePosts(r.Context(), p.ID, u.ID, moderator, usersPerPage+1, offset)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	path := pagePostsPath(p.ID)
	prev, next := profilePage(path, offset, len(posts) > usersPerPage)
	back := pagePath(p)
	if p.Kind == "personal" {
		back = "/members/" + p.OwnerID
		if p.OwnerID == u.ID {
			back = personalPath
		}
	}
	a.render(w, r, http.StatusOK, "pagePosts", view{Title: requestLanguage(r).T("Manage custom posts", "管理自定义帖子"), User: u,
		Data: struct {
			Path, Back, Prev, Next string
			Posts                  []store.ManagedPagePost
		}{path, back, prev, next, posts[:min(len(posts), usersPerPage)]}})
}

func (a *app) hidePagePost(w http.ResponseWriter, r *http.Request, u store.User) {
	pageID, postID := r.PathValue("pageID"), r.PathValue("postID")
	if !revisionID(pageID) || !revisionID(postID) {
		http.NotFound(w, r)
		return
	}
	if _, err := a.postingPage(r, u, false); err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	back := pagePostsPath(pageID)
	if !readForm(w, r) || r.PostForm.Get("confirm") != "hide" {
		a.problem(w, r, http.StatusBadRequest, u, "Confirm removal first.", back)
		return
	}
	if err := a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
		return a.store.HidePagePost(r.Context(), pageID, r.PathValue("board"), postID, u.ID)
	}); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
