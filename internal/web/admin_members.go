package web

import (
	"crypto/sha256"
	"net/http"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) setSharedAutoGrant(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["enabled"]) > 1 || (r.PostForm.Has("enabled") && r.PostForm.Get("enabled") != "yes") {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid automatic access setting.", "自动授权设置无效。"), adminPath)
		return
	}
	if err := a.store.SetSharedAutoGrant(r.Context(), u.ID, r.PostForm.Get("enabled") == "yes"); err != nil {
		a.fail(w, r, u, err, adminPath)
		return
	}
	http.Redirect(w, r, adminPath+"?result=auto-grant#shared-ai-heading", http.StatusSeeOther)
}

func (a *app) setMemberSuspension(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	id := r.PathValue("userID")
	if !revisionID(id) || !readForm(w, r) || len(r.PostForm["action"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid suspension form.", "停用账户表单无效。"), adminPath)
		return
	}
	action := r.PostForm.Get("action")
	if action != "suspend" && action != "unsuspend" {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid suspension form.", "停用账户表单无效。"), adminPath)
		return
	}
	if err := a.changeSuspension(r, u.ID, id, action == "suspend"); err != nil {
		a.fail(w, r, u, err, adminPath)
		return
	}
	http.Redirect(w, r, adminPath+"?result="+action+"#member-"+id, http.StatusSeeOther)
}

func (a *app) changeSuspension(r *http.Request, rootID, id string, suspended bool) error {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	hashes, err := a.store.SetSuspended(r.Context(), rootID, id, suspended)
	for _, hash := range hashes {
		if len(hash) == sha256.Size {
			a.credentials.remove([sha256.Size]byte(hash))
		}
	}
	return err
}
