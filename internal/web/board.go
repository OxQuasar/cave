package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/store"
)

const personalPath = "/personal"

func sharedPath(slug string) string { return "/shared/" + url.PathEscape(slug) }

type boardView struct {
	Page      store.Page
	Projects  []store.Project
	Blank     store.Project
	Admin     bool
	LiveURL   string
	Path      string
	Editor    editorView
	Settings  settingsView
	Proposals []store.Proposal
	OpenPanel string
}

func (v boardView) ReviewQuery() string {
	return "?" + url.Values{"from": {"board"}, "thread": {v.Editor.Active.ID}}.Encode()
}

type directoryView struct {
	Projects []store.Project
}

func (a *app) home(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "home", view{Title: "Cave", User: u})
}

func (a *app) directory(w http.ResponseWriter, r *http.Request, u store.User) {
	projects, err := a.store.RecentPublicProjects(r.Context(), "hacker-house", 6)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	a.render(w, r, http.StatusOK, "directory", view{
		Title: requestLanguage(r).T("Communities", "社区"), User: u, Data: directoryView{Projects: projects},
	})
}

func (a *app) sharedPage(r *http.Request) (store.Page, error) {
	p, err := a.store.GetPageBySlug(r.Context(), r.PathValue("slug"))
	if err == nil && p.Kind != "shared" {
		return store.Page{}, store.ErrNotFound
	}
	return p, err
}

func (a *app) board(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	v := boardView{Page: p, Path: sharedPath(p.Slug)}
	if a.preview != "" {
		v.LiveURL = a.preview + "/live/" + url.PathEscape(p.Slug) + "/"
	}
	v.Admin, err = a.pageAdmin(r, p, u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	if v.Admin {
		if err := a.loadBoardAdmin(r, u, &v); err != nil {
			a.fail(w, r, u, err, v.Path)
			return
		}
	}
	v.Projects, err = a.store.Projects(r.Context(), p.ID, v.Admin)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	a.render(w, r, http.StatusOK, "board", view{Title: p.Title, User: u, Data: v})
}

func (a *app) loadBoardAdmin(r *http.Request, u store.User, v *boardView) error {
	t, err := a.selectedThread(r, v.Page.ID, u)
	if err != nil {
		return err
	}
	v.Editor, err = a.loadEditor(r, u, v.Page.ID, t, boardEditor)
	if err != nil {
		return err
	}
	v.Proposals, err = a.store.Proposals(r.Context(), v.Page.ID, u.ID)
	if err != nil {
		return err
	}
	v.Settings = settingsView{aiStatus: aiStatus{AIKind: v.Editor.AIKind, AIProfile: "off"}, BoardPath: v.Path, ThreadID: v.Editor.Active.ID}
	v.OpenPanel = r.URL.Query().Get("panel")
	return nil
}

func (a *app) boardCredential(h func(http.ResponseWriter, *http.Request, store.User)) func(http.ResponseWriter, *http.Request, store.User) {
	return func(w http.ResponseWriter, r *http.Request, u store.User) {
		p, err := a.sharedPage(r)
		if err == nil {
			var admin bool
			admin, err = a.pageAdmin(r, p, u)
			if err == nil && !admin {
				err = store.ErrForbidden
			}
		}
		if err != nil {
			a.fail(w, r, u, err, "/")
			return
		}
		t, err := a.selectedThread(r, p.ID, u)
		if err != nil {
			a.fail(w, r, u, err, pagePath(p))
			return
		}
		query := url.Values{"panel": {"settings"}}
		if t.ID != "" {
			query.Set("thread", t.ID)
		}
		h(w, r.WithContext(context.WithValue(r.Context(), credentialReturnKey{}, pagePath(p)+"?"+query.Encode())), u)
	}
}

func validContact(contact string) bool {
	if len(contact) > 2048 || strings.ContainsAny(contact, " \\\t\r\n") {
		return false
	}
	u, err := url.Parse(contact)
	if err != nil || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https", "http":
		return u.Hostname() != ""
	case "mailto":
		return u.RawQuery == "" && !u.ForceQuery && !strings.ContainsAny(contact, "#%") && validEmail(u.Opaque)
	default:
		return false
	}
}

func validText(s string, maxRunes int) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, '\x00') && utf8.RuneCountInString(s) <= maxRunes
}

func (a *app) saveProject(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back := sharedPath(p.Slug)
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid project form.", back)
		return
	}
	project := store.Project{
		ID: r.PathValue("projectID"), PageID: p.ID, AuthorID: u.ID,
		Title:       strings.TrimSpace(r.PostForm.Get("title")),
		Description: strings.TrimSpace(r.PostForm.Get("description")),
		Needs:       strings.TrimSpace(r.PostForm.Get("needs")),
		Contact:     strings.TrimSpace(r.PostForm.Get("contact")),
	}
	if !validText(project.Title, 100) || !validText(project.Description, 1000) ||
		!validText(project.Needs, 500) || !validContact(project.Contact) {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a title (up to 100 characters), description (1,000), help needed (500), and an absolute HTTP(S) or email link.", back)
		return
	}
	if _, err := a.store.SaveProject(r.Context(), project); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) hideProject(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back := sharedPath(p.Slug)
	if err := a.store.HideProject(r.Context(), p.ID, r.PathValue("projectID"), u.ID); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
