package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

const notificationsPath = "/notifications"

// deletionForm is a deletion plus where its action forms return: the
// community board or the notifications page.
type deletionForm struct {
	store.Deletion
	Back string
}

func deletionFormView(lang language, d store.Deletion, back string) view {
	return view{Lang: lang, Data: deletionForm{Deletion: d, Back: back}}
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

func (a *app) registerDeletions(mux *http.ServeMux) {
	mux.HandleFunc("POST /shared/{slug}/deletion", a.route(true, a.proposeDeletion))
	mux.HandleFunc("POST /deletions/{id}", a.route(true, a.deletionAction))
	mux.HandleFunc("GET "+notificationsPath, a.route(true, a.notifications))
	mux.HandleFunc("POST "+notificationsPath+"/{id}", a.route(true, a.answerNotification))
}

func (a *app) proposeDeletion(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := sharedPath(p.Slug) + "?panel=admin"
	if !readForm(w, r) || r.PostForm.Get("confirm") != "on" {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Confirm that you understand how deletion works.", "请确认你已了解删除流程。"), back)
		return
	}
	err = a.store.ProposeDeletion(r.Context(), p.ID, u.ID)
	if errors.Is(err, store.ErrConflict) {
		a.problem(w, r, http.StatusConflict, u, lang.T("A deletion is already under way for this community.", "此社区已有进行中的删除流程。"), back)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// deletionAction handles an admin's vote and a member stepping up or withdrawing.
func (a *app) deletionAction(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	id := r.PathValue("id")
	if !revisionID(id) || !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid deletion form.", "删除表单无效。"), notificationsPath)
		return
	}
	d, err := a.store.GetDeletion(r.Context(), id, u.ID)
	if err != nil {
		a.fail(w, r, u, err, notificationsPath)
		return
	}
	back, board := notificationsPath, r.PostForm.Get("back") == "board"
	action := r.PostForm.Get("action")
	switch action {
	case "agree", "reject":
		if board {
			back = sharedPath(d.Slug) + "?panel=admin"
		}
		err = a.store.DecideDeletion(r.Context(), id, u.ID, action == "agree")
	case "step-up", "withdraw":
		if board {
			back = sharedPath(d.Slug) + "#deletion"
		}
		err = a.store.Volunteer(r.Context(), id, u.ID, action == "step-up")
	default:
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid deletion form.", "删除表单无效。"), notificationsPath)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		a.problem(w, r, http.StatusConflict, u, lang.T("This deletion has moved on: the vote or the week is over.", "此删除流程已进入下一阶段：投票或报名周期已结束。"), back)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) notifications(w http.ResponseWriter, r *http.Request, u store.User) {
	list, err := a.store.ReadNotifications(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, http.StatusOK, "notifications", view{Title: "Notifications", User: u, Data: list})
}

// answerNotification records a decision on an actionable notice.
func (a *app) answerNotification(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	action := ""
	if err == nil && id > 0 && readForm(w, r) && len(r.PostForm["action"]) == 1 {
		action = r.PostForm.Get("action")
	}
	back := notificationsPath + "#n-" + strconv.FormatInt(id, 10)
	switch action {
	case "accept", "decline":
		err := a.store.AnswerCommunityInvite(r.Context(), id, u.ID, action == "accept")
		if errors.Is(err, store.ErrConflict) {
			a.problem(w, r, http.StatusConflict, u, lang.T("You already answered this invitation.", "你已回复此邀请。"), back)
		} else if err != nil {
			a.fail(w, r, u, err, back)
		} else {
			http.Redirect(w, r, back, http.StatusSeeOther)
		}
		return
	case "stay", "leave":
	default:
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid notification form.", "通知表单无效。"), notificationsPath)
		return
	}
	err = a.store.AnswerHandover(r.Context(), id, u.ID, action == "stay")
	if errors.Is(err, store.ErrAdminChangesPaused) {
		a.adminChangesPaused(w, r, u, back)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		a.problem(w, r, http.StatusConflict, u, lang.T("You already answered, or you are this community’s last admin.", "你已经回复过，或你是此社区的最后一位管理员。"), back)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
