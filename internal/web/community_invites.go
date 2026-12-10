package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) saveCommunityOpenJoin(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	q := url.Values{"panel": {"admin"}}
	if draftView(r) {
		q.Set("view", "draft")
		if thread := r.URL.Query().Get("thread"); revisionID(thread) {
			q.Set("thread", thread)
		}
	}
	path := sharedPath(p.Slug)
	back := path + "?" + q.Encode()
	if !readForm(w, r) {
		a.invalidCommunityMembership(w, r, u, back)
		return
	}
	values := r.PostForm["open_join"]
	if len(values) > 1 || (len(values) == 1 && values[0] != "yes") {
		a.invalidCommunityMembership(w, r, u, back)
		return
	}
	if err := a.store.SetCommunityOpenJoin(r.Context(), p.ID, u.ID, len(values) == 1); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	q.Set("membership", "saved")
	http.Redirect(w, r, path+"?"+q.Encode(), http.StatusSeeOther)
}

type communityInviteView struct {
	Title, Path, Query string
	Matches            []store.Profile
	Sent               bool
}

func (a *app) communityInviteForm(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := sharedPath(p.Slug)
	lang := requestLanguage(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q != "" && !validText(q, 64) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Search for an alias of up to 64 characters.", "请搜索不超过 64 个字符的昵称。"), path+"/invite")
		return
	}
	matches, err := a.store.SearchCommunityInvitees(r.Context(), p.ID, u.ID, q)
	if err != nil {
		a.fail(w, r, u, err, path)
		return
	}
	a.render(w, r, http.StatusOK, "communityInvite", view{Title: lang.T("Add user", "添加成员"), User: u,
		Data: communityInviteView{Title: p.Title, Path: path, Query: q, Matches: matches, Sent: r.URL.Query().Get("sent") == "yes"}})
}

func (a *app) inviteCommunityMember(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := sharedPath(p.Slug) + "/invite"
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["user_id"]) != 1 || !revisionID(r.PostForm.Get("user_id")) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Choose a member to invite.", "请选择要邀请的成员。"), back)
		return
	}
	switch err := a.store.InviteCommunityMember(r.Context(), p.ID, u.ID, r.PostForm.Get("user_id")); {
	case errors.Is(err, store.ErrConflict):
		a.problem(w, r, http.StatusConflict, u, lang.T("This user can’t be invited or already has a pending invite.", "此用户无法受邀，或已有待处理的邀请。"), back)
	case err != nil:
		a.fail(w, r, u, err, back)
	default:
		http.Redirect(w, r, back+"?sent=yes", http.StatusSeeOther)
	}
}
