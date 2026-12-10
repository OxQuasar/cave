package web

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/OxQuasar/cave/internal/postboard"
	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) registerPagePosts(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/pages/{pageID}/posts/{board}", a.route(false, a.postBoardDetails))
	mux.HandleFunc("POST /api/pages/{pageID}/posts/{board}", a.route(true, a.publishPagePost))
	mux.HandleFunc("GET /api/pages/{pageID}/posts/{board}/{postID}/delete", a.route(false, a.confirmPagePostDelete))
	mux.HandleFunc("POST /api/pages/{pageID}/posts/{board}/{postID}/delete", a.route(true, a.deletePagePost))
	mux.HandleFunc("POST /shared/{slug}/projects/{projectID}/delete", a.route(true, a.deleteProjectForm))
	mux.HandleFunc("GET /pages/{pageID}/posts", a.route(true, a.managePagePosts))
	mux.HandleFunc("POST /pages/{pageID}/posts/{board}/{postID}/hide", a.route(true, a.hidePagePost))
}

func pagePostsPath(id string) string { return "/pages/" + id + "/posts" }

func (a *app) postingPage(r *http.Request) (store.Page, error) {
	id := r.PathValue("pageID")
	if !revisionID(id) {
		return store.Page{}, store.ErrNotFound
	}
	p, err := a.store.GetPage(r.Context(), id)
	if err == nil && p.Kind != "personal" && p.Kind != "shared" {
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
	status, message := http.StatusInternalServerError, lang.T("Cave could not publish the post.", "Cave 未能发布此帖子。")
	switch {
	case errors.Is(err, store.ErrInvalidPost):
		status, message = 400, lang.T("Check the required fields and text lengths.", "请检查必填字段和文字长度。")
	case errors.Is(err, store.ErrNotFound):
		status, message = 404, lang.T("This board is not available on the published page.", "已发布页面上没有此板块。")
	case errors.Is(err, store.ErrForbidden):
		status, message = 403, lang.T("You can no longer post from this session.", "此会话已无法发帖。")
	case errors.Is(err, store.ErrConflict):
		status, message = 409, lang.T("The published page changed. Close this dialog and try again.", "已发布页面已更新。请关闭对话框后重试。")
	case errors.Is(err, store.ErrPostLimit):
		status, message = 429, lang.T("Posting limit reached. Try again later.", "发帖已达上限，请稍后重试。")
	default:
		a.config.Log.Error("page posting request failed", "error", err)
	}
	postJSON(w, status, map[string]string{"error": message})
}

func (a *app) postBoardDetails(w http.ResponseWriter, r *http.Request, u store.User) {
	if u.ID == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !u.Approved {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p, err := a.postingPage(r)
	if err != nil {
		a.postFailure(w, r, err)
		return
	}
	key := r.PathValue("board")
	board, err := a.store.PostBoard(r.Context(), p, key)
	if err != nil {
		a.postFailure(w, r, err)
		return
	}
	lang := requestLanguage(r)
	switch key {
	case postboard.Projects:
		board.Label = lang.T("Project board", "项目板")
		board.Fields[0].Label = lang.T("Help needed", "需要的帮助")
		board.Fields[1].Label = lang.T("Public contact link", "公开联系方式")
	case postboard.Forum:
		board.Label = lang.T("Forum discussions", "论坛讨论")
	}
	title := p.Title
	if p.Kind == "personal" {
		profile, err := a.store.PublicProfile(r.Context(), p.OwnerID)
		if err != nil {
			a.postFailure(w, r, err)
			return
		}
		title = profile.DisplayAlias()
	}
	postJSON(w, http.StatusOK, struct {
		postboard.Board
		Page     string `json:"page"`
		Revision string `json:"revision"`
	}{board, title, p.PublicRevisionID()})
}

func (a *app) publishPagePost(w http.ResponseWriter, r *http.Request, u store.User) {
	var input struct {
		postboard.Content
		Revision string `json:"revision"`
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	r.Body = http.MaxBytesReader(w, r.Body, 48<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if media != "application/json" || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !revisionID(input.Revision) {
		a.postFailure(w, r, store.ErrInvalidPost)
		return
	}
	pageID, key := r.PathValue("pageID"), r.PathValue("board")
	if !revisionID(pageID) || !postboard.ValidName(key) {
		a.postFailure(w, r, store.ErrNotFound)
		return
	}
	var id string
	err := a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
		var err error
		id, err = a.store.AddPagePost(r.Context(), pageID, u.ID, key, input.Revision, input.Content)
		return err
	})
	if err != nil {
		a.postFailure(w, r, err)
		return
	}
	postJSON(w, http.StatusCreated, map[string]string{"status": "published", "id": id})
}

func pagePostTarget(r *http.Request) (pageID, board, id string, ok bool) {
	pageID, board, id = r.PathValue("pageID"), r.PathValue("board"), r.PathValue("postID")
	return pageID, board, id, revisionID(pageID) && postboard.ValidName(board) && revisionID(id)
}

func (a *app) postDeleteFailure(w http.ResponseWriter, r *http.Request, err error) {
	lang := requestLanguage(r)
	status, message := http.StatusInternalServerError, lang.T("Cave could not delete this post.", "Cave 未能删除此帖子。")
	switch {
	case errors.Is(err, store.ErrNotFound):
		status, message = http.StatusNotFound, lang.T("Only the author can delete this post, or it no longer exists.", "只有作者可以删除此帖子，或帖子已不存在。")
	case errors.Is(err, store.ErrForbidden):
		status, message = http.StatusForbidden, lang.T("You can no longer delete posts from this session.", "此会话已无法删除帖子。")
	default:
		a.config.Log.Error("page post deletion failed", "error", err)
	}
	postJSON(w, status, map[string]string{"error": message})
}

func (a *app) confirmPagePostDelete(w http.ResponseWriter, r *http.Request, u store.User) {
	if u.ID == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !u.Approved {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	_, key, id, ok := pagePostTarget(r)
	if !ok {
		a.postDeleteFailure(w, r, store.ErrNotFound)
		return
	}
	p, err := a.postingPage(r)
	if err != nil {
		a.postDeleteFailure(w, r, err)
		return
	}
	summary, err := a.store.OwnPostSummary(r.Context(), p, key, id, u.ID)
	if err != nil {
		a.postDeleteFailure(w, r, err)
		return
	}
	postJSON(w, http.StatusOK, map[string]string{"summary": summary, "page": p.Title})
}

func (a *app) deletePagePost(w http.ResponseWriter, r *http.Request, u store.User) {
	pageID, key, id, ok := pagePostTarget(r)
	if !ok {
		a.postDeleteFailure(w, r, store.ErrNotFound)
		return
	}
	var input struct{ Confirm bool }
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if media != "application/json" || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !input.Confirm {
		postJSON(w, http.StatusBadRequest, map[string]string{"error": requestLanguage(r).T("Confirm deletion first.", "请先确认删除。")})
		return
	}
	if err := a.deleteOwnedPost(r, u, pageID, key, id); err != nil {
		a.postDeleteFailure(w, r, err)
		return
	}
	postJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})
}

func (a *app) deleteOwnedPost(r *http.Request, u store.User, pageID, key, id string) error {
	return a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
		return a.store.DeletePagePost(r.Context(), pageID, key, id, u.ID)
	})
}

func (a *app) deleteProjectForm(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := sharedPath(p.Slug) + "/projects"
	id := r.PathValue("projectID")
	if !revisionID(id) || !readForm(w, r) || r.PostForm.Get("confirm") != "delete" {
		a.problem(w, r, http.StatusBadRequest, u, requestLanguage(r).T("Confirm deletion first.", "请先确认删除。"), back)
		return
	}
	if err := a.deleteOwnedPost(r, u, p.ID, postboard.Projects, id); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) managePagePosts(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.postingPage(r)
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
	back := sharedPath(p.Slug)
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
	back := pagePostsPath(pageID)
	if !readForm(w, r) || strings.TrimSpace(r.PostForm.Get("confirm")) != "hide" {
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
