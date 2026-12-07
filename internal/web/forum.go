package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	forumPath     = "/forum"
	accountPath   = personalPath + "/settings"
	forumPageSize = 20
)

type forumView struct {
	Page       store.Page
	Admin      bool
	LiveURL    string
	Posts      []store.ForumPost
	Post       store.ForumPost
	Comments   []store.ForumComment
	Prev, Next string
}

func (a *app) registerForum(mux *http.ServeMux) {
	mux.HandleFunc("GET "+forumPath, a.route(false, a.forum))
	mux.HandleFunc("GET "+forumPath+"/{postID}", a.route(false, a.forumThread))
	mux.HandleFunc("POST "+forumPath+"/posts", a.route(true, a.addForumPost))
	mux.HandleFunc("POST "+forumPath+"/{postID}/comments", a.forumAction(a.addForumComment))
	mux.HandleFunc("POST "+forumPath+"/{postID}/like", a.forumAction(a.setForumLike))
	mux.HandleFunc("POST "+forumPath+"/{postID}/delete", a.forumAction(a.deleteForumPost))
	mux.HandleFunc("POST "+forumPath+"/{postID}/hide", a.forumAction(a.hideForumItem))
	mux.HandleFunc("POST "+forumPath+"/{postID}/comments/{commentID}/hide", a.forumAction(a.hideForumItem))
	mux.HandleFunc("GET /shared/"+store.ForumSlug, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, forumPath, http.StatusPermanentRedirect)
	})
}

func (a *app) forumAction(h func(http.ResponseWriter, *http.Request, store.User)) http.HandlerFunc {
	return a.route(true, func(w http.ResponseWriter, r *http.Request, u store.User) {
		// Only canonical IDs can be used in post-action redirect paths.
		if !revisionID(r.PathValue("postID")) || (r.PathValue("commentID") != "" && !revisionID(r.PathValue("commentID"))) {
			a.fail(w, r, u, store.ErrNotFound, forumPath)
			return
		}
		h(w, r, u)
	})
}

func (a *app) forumPage(r *http.Request) (store.Page, error) {
	p, err := a.store.GetPageBySlug(r.Context(), store.ForumSlug)
	if err == nil && p.Kind != "shared" {
		return store.Page{}, store.ErrNotFound
	}
	return p, err
}

func forumOffset(r *http.Request) int {
	n, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 31)
	if err != nil || n < 0 || n%forumPageSize != 0 {
		return 0
	}
	return int(n)
}

func forumWindow[T any](rows []T, path string, offset int, v *forumView) []T {
	if offset > 0 {
		v.Prev = fmt.Sprintf("%s?offset=%d", path, offset-forumPageSize)
	}
	if len(rows) > forumPageSize {
		v.Next = fmt.Sprintf("%s?offset=%d", path, offset+forumPageSize)
		return rows[:forumPageSize]
	}
	return rows
}

func (a *app) forum(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.forumPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	admin, err := a.pageAdmin(r, p, u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	offset := forumOffset(r)
	posts, err := a.store.ForumPosts(r.Context(), p.ID, u.ID, forumPageSize+1, offset)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	v := forumView{Page: p, Admin: admin}
	if a.preview != "" {
		v.LiveURL = a.preview + "/live/" + store.ForumSlug + "/"
	}
	v.Posts = forumWindow(posts, forumPath, offset, &v)
	a.render(w, r, http.StatusOK, "forum", view{Title: requestLanguage(r).T("Forum", "论坛"), User: u, Data: v})
}

func (a *app) forumThread(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.forumPage(r)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	post, err := a.store.ForumPost(r.Context(), p.ID, u.ID, r.PathValue("postID"))
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	admin, err := a.pageAdmin(r, p, u)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	offset := forumOffset(r)
	comments, err := a.store.ForumComments(r.Context(), p.ID, post.ID, forumPageSize+1, offset)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	v := forumView{Post: post, Admin: admin}
	v.Comments = forumWindow(comments, forumPath+"/"+post.ID, offset, &v)
	a.render(w, r, http.StatusOK, "forumThread", view{Title: requestLanguage(r).T("Discussion", "讨论"), User: u, Data: v})
}

func (a *app) addForumPost(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid forum form.", forumPath)
		return
	}
	title := strings.TrimSpace(r.PostForm.Get("title"))
	body := strings.TrimSpace(r.PostForm.Get("body"))
	if !validText(title, 120) || !validText(body, 2500) {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a title (up to 120 characters) and a post (up to 2,500 characters).", forumPath)
		return
	}
	p, err := a.forumPage(r)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	id, err := a.store.AddForumPost(r.Context(), p.ID, u.ID, title, body)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	http.Redirect(w, r, forumPath+"/"+id, http.StatusSeeOther)
}

func (a *app) addForumComment(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid forum form.", forumPath)
		return
	}
	body := strings.TrimSpace(r.PostForm.Get("body"))
	if !validText(body, 2000) {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a comment up to 2,000 characters.", forumPath)
		return
	}
	p, err := a.forumPage(r)
	if err == nil {
		err = a.store.AddForumComment(r.Context(), p.ID, r.PathValue("postID"), u.ID, body)
	}
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	http.Redirect(w, r, forumPath+"/"+r.PathValue("postID")+"#comments", http.StatusSeeOther)
}

func (a *app) setForumLike(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid forum form.", forumPath)
		return
	}
	value := r.PostForm.Get("like")
	if value != "yes" && value != "no" {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid forum form.", forumPath)
		return
	}
	p, err := a.forumPage(r)
	if err == nil {
		err = a.store.SetForumLike(r.Context(), p.ID, r.PathValue("postID"), u.ID, value == "yes")
	}
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	http.Redirect(w, r, forumPath+"/"+r.PathValue("postID"), http.StatusSeeOther)
}

func (a *app) deleteForumPost(w http.ResponseWriter, r *http.Request, u store.User) {
	postID := r.PathValue("postID")
	back := forumPath + "/" + postID
	if !readForm(w, r) || r.PostForm.Get("confirmation") != "delete" {
		a.problem(w, r, http.StatusBadRequest, u, "Confirm that you want to delete this post.", back)
		return
	}
	p, err := a.forumPage(r)
	if err == nil {
		err = a.store.DeleteForumPost(r.Context(), p.ID, postID, u.ID)
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, forumPath, http.StatusSeeOther)
}

func (a *app) hideForumItem(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.forumPage(r)
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	admin, err := a.pageAdmin(r, p, u)
	if err == nil && !admin {
		err = store.ErrForbidden
	}
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	postID, commentID := r.PathValue("postID"), r.PathValue("commentID")
	target := forumPath
	if commentID != "" {
		err = a.store.HideForumComment(r.Context(), p.ID, postID, commentID)
		target += "/" + postID + "#comments"
	} else {
		err = a.store.HideForumPost(r.Context(), p.ID, postID)
	}
	if err != nil {
		a.fail(w, r, u, err, forumPath)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *app) accountSettings(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "accountSettings", view{Title: requestLanguage(r).T("Settings", "设置"), User: u, PersonalTab: "account", Data: r.URL.Query().Get("saved") == "alias"})
}

func (a *app) saveAlias(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) || len(r.PostForm["alias"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid alias form.", accountPath)
		return
	}
	alias := strings.TrimSpace(r.PostForm["alias"][0])
	if alias != "" && (!validText(alias, 32) || strings.ContainsFunc(alias, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) || r == ' ' || r == '-' || r == '_')
	})) {
		a.problem(w, r, http.StatusBadRequest, u, "Use up to 32 letters, numbers, spaces, hyphens or underscores for your alias.", accountPath)
		return
	}
	if err := a.store.SetAlias(r.Context(), u.ID, alias); err != nil {
		a.fail(w, r, u, err, accountPath)
		return
	}
	http.Redirect(w, r, accountPath+"?saved=alias", http.StatusSeeOther)
}
