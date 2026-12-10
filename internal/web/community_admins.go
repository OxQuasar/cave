package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) changeCommunityAdmin(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := sharedPath(p.Slug)
	target := r.PathValue("userID")
	lang := requestLanguage(r)
	if !revisionID(target) || !readForm(w, r) || len(r.PostForm["action"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid admin form.", "管理员表单无效。"), path)
		return
	}
	var back string
	action := r.PostForm.Get("action")
	switch action {
	case "grant":
		back = path + "/members"
		if offset := profileOffset(r); offset > 0 {
			back += "?offset=" + strconv.Itoa(offset)
		}
	case "remove":
		query := url.Values{"panel": {"admin"}}
		if r.URL.Query().Get("view") == "draft" {
			query.Set("view", "draft")
		}
		if thread := r.URL.Query().Get("thread"); revisionID(thread) {
			query.Set("thread", thread)
		}
		back = path + "?" + query.Encode()
	default:
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid admin form.", "管理员表单无效。"), path)
		return
	}
	switch err := a.store.SetCommunityAdmin(r.Context(), p.ID, u.ID, target, action == "grant"); {
	case errors.Is(err, store.ErrAdminChangesPaused):
		a.adminChangesPaused(w, r, u, back)
	case errors.Is(err, store.ErrConflict):
		a.problem(w, r, http.StatusConflict, u, lang.T("That member’s role or membership has changed. Check the roster and try again.", "该成员的权限或成员资格已变化，请查看名单后重试。"), back)
	case err != nil:
		a.fail(w, r, u, err, back)
	default:
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
}

func (a *app) adminChangesPaused(w http.ResponseWriter, r *http.Request, u store.User, back string) {
	a.problem(w, r, http.StatusConflict, u, requestLanguage(r).T("Admin changes are paused while community deletion is in progress.", "社区删除流程进行期间，暂停更改管理员。"), back)
}
