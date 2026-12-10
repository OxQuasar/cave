package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	accountPath  = personalPath + "/settings"
	usersPath    = "/users"
	usersPerPage = 50
)

type usersView struct {
	Profiles   []store.DirectoryProfile
	Prev, Next string
}

type memberProfileView struct {
	store.Profile
	Bookmarks []store.Bookmark
	Frame     pageFrame
}

func profileOffset(r *http.Request) int {
	n, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 31)
	if err != nil || n < 0 || n%usersPerPage != 0 {
		return 0
	}
	return int(n)
}

func profilePage(path string, offset int, more bool) (prev, next string) {
	if offset > 0 {
		prev = fmt.Sprintf("%s?offset=%d", path, offset-usersPerPage)
	}
	if more {
		next = fmt.Sprintf("%s?offset=%d", path, offset+usersPerPage)
	}
	return prev, next
}

func (a *app) users(w http.ResponseWriter, r *http.Request, u store.User) {
	offset := profileOffset(r)
	profiles, err := a.store.DirectoryProfiles(r.Context(), usersPerPage+1, offset)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	data := usersView{Profiles: profiles[:min(len(profiles), usersPerPage)]}
	data.Prev, data.Next = profilePage(usersPath, offset, len(profiles) > usersPerPage)
	a.render(w, r, http.StatusOK, "users", view{Title: requestLanguage(r).T("Users", "用户"), User: u, Data: data})
}

func (a *app) revealMemberEmail(w http.ResponseWriter, r *http.Request, _ store.User) {
	id := r.PathValue("userID")
	if !revisionID(id) {
		http.NotFound(w, r)
		return
	}
	email, err := a.store.MemberEmail(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.config.Log.Error("look up directory email", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(email))
}

func (a *app) memberProfile(w http.ResponseWriter, r *http.Request, u store.User) {
	id := r.PathValue("userID")
	if !revisionID(id) {
		a.fail(w, r, u, store.ErrNotFound, "/")
		return
	}
	p, err := a.store.PublicProfile(r.Context(), id)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	page, err := a.store.PersonalPage(r.Context(), p.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.fail(w, r, u, err, "/users")
		return
	}
	lang := requestLanguage(r)
	v, err := a.publicHome(r.Context(), page, p, lang)
	if err != nil {
		a.fail(w, r, u, err, "/users")
		return
	}
	a.render(w, r, http.StatusOK, "memberProfile", view{Title: lang.T("Member profile", "成员资料"), User: u, ExternalApps: v.Frame.URL != "", Data: v})
}

func (a *app) publicHome(ctx context.Context, page store.Page, p store.Profile, lang language) (memberProfileView, error) {
	v := memberProfileView{Profile: p, Frame: newPageFrame(page, a.publishedCanvasURL(page), lang.T("Published homepage", "已发布的个人主页"))}
	if !v.Frame.Available {
		var err error
		v.Bookmarks, err = a.store.PublicBookmarks(ctx, p.ID)
		return v, err
	}
	return v, nil
}

func (a *app) accountSettings(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "accountSettings", view{Title: requestLanguage(r).T("Settings", "设置"), User: u, PersonalTab: "account", Data: r.URL.Query().Get("saved") == "profile"})
}

func validShareEmail(r *http.Request) bool {
	values := r.PostForm["share_email"]
	return len(values) == 0 || (len(values) == 1 && values[0] == "yes")
}

func (a *app) saveProfile(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["alias"]) != 1 || len(r.PostForm["about_me"]) != 1 || !validShareEmail(r) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid profile form.", "公开资料表单无效。"), accountPath)
		return
	}
	alias := strings.TrimSpace(r.PostForm.Get("alias"))
	about := strings.TrimSpace(r.PostForm.Get("about_me"))
	if (alias != "" && !validAlias(alias)) || (about != "" && !validText(about, 500)) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Use up to 32 letters, numbers, spaces, hyphens or underscores for your alias, and up to 500 characters for About me.", "昵称最多 32 个字符，可使用文字、数字、空格、连字符和下划线；自我介绍最多 500 个字符。"), accountPath)
		return
	}
	if err := a.store.SetProfile(r.Context(), u.ID, alias, about, r.PostForm.Get("share_email") == "yes"); err != nil {
		a.fail(w, r, u, err, accountPath)
		return
	}
	http.Redirect(w, r, accountPath+"?saved=profile", http.StatusSeeOther)
}
