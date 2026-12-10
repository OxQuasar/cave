package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	entryPath = "/enter"
	rootPath  = "/admin/entry"
)

type entryView struct {
	Status, Alias, Intro string
	RequireApproval      bool
	ShareEmail           bool
}

type entryReviewView struct {
	store.EntryQueue
	Notice string
}

func (a *app) registerEntry(mux *http.ServeMux) {
	mux.HandleFunc("GET "+entryPath, a.sessionRoute(a.enter))
	mux.HandleFunc("POST "+entryPath, a.sessionRoute(a.submitEntry))
	mux.HandleFunc("GET "+rootPath, a.rootRoute(a.entryQueue))
	mux.HandleFunc("POST "+rootPath+"/{id}", a.rootRoute(a.reviewEntry))
}

func (a *app) rootRoute(h userHandler) http.HandlerFunc {
	return a.route(true, func(w http.ResponseWriter, r *http.Request, u store.User) {
		if !u.RootAdmin {
			a.fail(w, r, u, store.ErrForbidden, "/")
			return
		}
		h(w, r, u)
	})
}

func validAlias(alias string) bool {
	return validText(alias, 32) && !strings.ContainsFunc(alias, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) || r == ' ' || r == '-' || r == '_')
	})
}

func entryNext(r *http.Request) string {
	if next := loginNext(r); communityLoginDestination(next) != "" {
		return next
	}
	return ""
}

func admittedPath(next string) string {
	if target := communityLoginDestination(next); target != "" {
		return target
	}
	return personalPath
}

func (a *app) enter(w http.ResponseWriter, r *http.Request, u store.User) {
	next := entryNext(r)
	if u.Approved {
		http.Redirect(w, r, admittedPath(next), http.StatusSeeOther)
		return
	}
	status, err := a.store.EntryStatus(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	if status == "approved" { // Approval may have committed since session lookup.
		http.Redirect(w, r, admittedPath(next), http.StatusSeeOther)
		return
	}
	a.render(w, r, http.StatusOK, "enter", view{Title: "Enter", User: u, Next: next, Data: entryView{Status: status, RequireApproval: a.config.RequireApproval, ShareEmail: true}})
}

func (a *app) submitEntry(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) || !validShareEmail(r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid entry form.", entryPath)
		return
	}
	next := entryNext(r)
	if u.Approved {
		http.Redirect(w, r, admittedPath(next), http.StatusSeeOther)
		return
	}
	back := withLoginNext(entryPath, next)
	alias := strings.TrimSpace(r.PostForm.Get("alias"))
	intro := strings.TrimSpace(r.PostForm.Get("intro"))
	shareEmail := r.PostForm.Get("share_email") == "yes"
	lang := requestLanguage(r)
	password := r.PostForm.Get("password")
	var message string
	if !validAlias(alias) || !validText(intro, 500) {
		message = lang.T("Use 1–32 letters, numbers, spaces, hyphens or underscores for your alias, and 1–500 characters for your intro.", "昵称须为 1 至 32 个字符，可使用文字、数字、空格、连字符和下划线；简介须为 1 至 500 个字符。")
	} else if !validNewPassword(password) {
		message = passwordRule(lang)
	}
	if message != "" {
		a.render(w, r, http.StatusBadRequest, "enter", view{Title: "Enter", User: u, Back: back, Next: next, Message: message,
			Data: entryView{Alias: alias, Intro: intro, RequireApproval: a.config.RequireApproval, ShareEmail: shareEmail}})
		return
	}
	if !a.startPasswordWork(w, r, u, back) {
		return
	}
	passwordHash := hashPassword(password)
	<-passwordWork
	session := requestSession(r)
	err := a.store.SubmitEntry(r.Context(), u.ID, alias, intro, string(lang), store.EntryOptions{
		RequireApproval: a.config.RequireApproval, ShareEmail: shareEmail, PasswordHash: passwordHash, SessionHash: session.hash[:],
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		a.fail(w, r, u, err, back)
		return
	}
	target := back
	if err == nil && !a.config.RequireApproval {
		target = admittedPath(next)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *app) entryQueue(w http.ResponseWriter, r *http.Request, u store.User) {
	queue, err := a.store.Entries(r.Context())
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	a.render(w, r, http.StatusOK, "entryQueue", view{Title: "Entry queue", User: u,
		Data: entryReviewView{EntryQueue: queue, Notice: r.URL.Query().Get("result")}})
}

func (a *app) reviewEntry(w http.ResponseWriter, r *http.Request, u store.User) {
	id := r.PathValue("id")
	if !revisionID(id) {
		a.fail(w, r, u, store.ErrNotFound, rootPath)
		return
	}
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid entry form.", rootPath)
		return
	}
	action := r.PostForm.Get("action")
	result := ""
	switch action {
	case "approve", "decline":
		if err := a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
			return a.store.DecideEntry(r.Context(), u.ID, id, action == "approve")
		}); err != nil {
			if errors.Is(err, store.ErrConflict) {
				a.problem(w, r, http.StatusConflict, u, "This application is no longer pending.", rootPath)
				return
			}
			a.fail(w, r, u, err, rootPath)
			return
		}
		result = "declined"
		if action == "approve" {
			result = a.sendEntryApproval(id)
		}
	case "retry":
		result = a.sendEntryApproval(id)
	default:
		a.problem(w, r, http.StatusBadRequest, u, "Invalid entry form.", rootPath)
		return
	}
	http.Redirect(w, r, rootPath+"?result="+result, http.StatusSeeOther)
}

func (a *app) sendEntryApproval(id string) string {
	// Once approved, finish notifying even if the admin closes the browser.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if a.config.Mailer == nil {
		return "mail-failed"
	}
	email, storedLang, err := a.store.ClaimEntryMail(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return "mail-unavailable"
	}
	if err != nil {
		a.config.Log.Warn("Could not claim Cave entry approval email")
		return "mail-failed"
	}
	lang := language(storedLang)
	subject := lang.T("You’re approved to enter Cave", "你已获准加入 Cave")
	body := lang.T("Your Cave membership is approved and your homepage is ready.\n\nEnter Cave:", "你已成为 Cave 成员，个人主页也已就绪。\n\n进入 Cave：")
	if err := a.config.Mailer(email, subject, body+"\n"+a.origin+personalPath+"\n"); err != nil {
		a.config.Log.Warn("Cave entry approval email could not be sent")
		return "mail-failed"
	}
	if err := a.store.MarkEntryMailSent(ctx, id); err != nil {
		a.config.Log.Warn("Cave entry approval email sent but could not be recorded")
		return "mail-unrecorded"
	}
	return "mail-sent"
}
