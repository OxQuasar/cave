package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/store"
)

const personalPath = "/personal"

func sharedPath(slug string) string {
	if slug == store.ForumSlug {
		return forumPath
	}
	return "/shared/" + url.PathEscape(slug)
}

type boardView struct {
	Page       store.Page
	Projects   []store.Project
	Blank      store.Project
	Admin      bool
	LiveURL    string
	Path       string
	Editor     editorView
	Settings   settingsView
	Proposals  []store.Proposal
	OpenPanel  string
	AboutSaved bool
}

type communityLink struct{ Title, Path, About string }

func (v boardView) ReviewQuery() string {
	return "?" + url.Values{"from": {"board"}, "thread": {v.Editor.Active.ID}}.Encode()
}

func (a *app) home(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "home", view{Title: "Cave", User: u})
}

func (a *app) directory(w http.ResponseWriter, r *http.Request, u store.User) {
	pages, err := a.store.SharedPages(r.Context())
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	links := make([]communityLink, 0, len(pages))
	for _, p := range pages {
		if p.Slug != store.ForumSlug {
			links = append(links, communityLink{Title: p.Title, Path: sharedPath(p.Slug), About: p.About})
		}
	}
	a.render(w, r, http.StatusOK, "directory", view{Title: requestLanguage(r).T("Communities", "社区"), User: u, Data: links})
}

const newCommunityPath = "/directory/new"

type communityForm struct{ Name, About string }

func (a *app) newCommunity(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "newCommunity", view{Title: "Create community", User: u})
}

func (a *app) createCommunity(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["name"]) != 1 || len(r.PostForm["about"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid community form.", "社区表单无效。"), newCommunityPath)
		return
	}
	form := communityForm{Name: strings.Join(strings.Fields(r.PostForm.Get("name")), " "), About: strings.TrimSpace(r.PostForm.Get("about"))}
	retry := func(message string) {
		a.render(w, r, http.StatusBadRequest, "newCommunity", view{Title: "Create community", User: u, Back: newCommunityPath, Message: message, Data: form})
	}
	if !validText(form.Name, 60) || strings.ContainsFunc(form.Name, unicode.IsControl) || !validText(form.About, 280) {
		retry(lang.T("Enter a name of 1–60 characters and an About of 1–280 characters.", "请输入 1 至 60 个字符的名称和 1 至 280 个字符的简介。"))
		return
	}
	p, err := a.store.CreateCommunity(r.Context(), u.ID, form.Name, form.About, communityFiles(form, lang))
	if errors.Is(err, store.ErrConflict) {
		retry(lang.T("A community with this name already exists.", "已有同名社区。"))
		return
	}
	if err != nil {
		a.fail(w, r, u, err, newCommunityPath)
		return
	}
	http.Redirect(w, r, sharedPath(p.Slug), http.StatusSeeOther)
}

// communityFiles is the blank starting page for a new community.
func communityFiles(f communityForm, lang language) map[string]string {
	name, about := html.EscapeString(f.Name), html.EscapeString(f.About)
	return map[string]string{
		"index.html": `<!doctype html>
<html lang="` + lang.T("en", "zh-CN") + `"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + name + `</title>
<link rel="stylesheet" href="style.css"><main><h1>` + name + `</h1><p>` + about + `</p></main>
<script src="script.js" defer></script></html>
`,
		"style.css": `body {
  margin: 0;
  color: #e5e4db;
  background: #101010;
  font: 1rem/1.6 ui-monospace, SFMono-Regular, Consolas, monospace;
}
main { max-width: 42rem; margin: auto; padding: clamp(1.5rem, 6vw, 3rem); }
h1 { margin: 0 0 .75rem; font-size: 1.6rem; border-bottom: 1px solid #3b3e36; padding-bottom: .5rem; }
p { margin: 0; color: #a9aaa0; white-space: pre-line; }
a { color: #a4d879; }
`,
		"script.js": "// Add browser interactions here.\n",
	}
}

func (a *app) sharedPage(r *http.Request) (store.Page, error) {
	p, err := a.store.GetPageBySlug(r.Context(), r.PathValue("slug"))
	if err == nil && (p.Kind != "shared" || p.Slug == store.ForumSlug) {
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
	status := v.Editor.aiStatus
	status.AIProfile = "off" // Admin chat never uses Cave's default provider.
	v.Settings = settingsView{aiStatus: status, BoardPath: v.Path, ThreadID: v.Editor.Active.ID}
	v.OpenPanel = r.URL.Query().Get("panel")
	v.AboutSaved = r.URL.Query().Get("about") == "saved"
	return nil
}

func (a *app) saveCommunityAbout(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := sharedPath(p.Slug)
	back := path + "?panel=admin"
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["about"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid About form.", "简介表单无效。"), back)
		return
	}
	about := strings.TrimSpace(r.PostForm.Get("about"))
	if !validText(about, 280) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Enter a description of 1–280 characters.", "请输入 1 至 280 个字符的简介。"), back)
		return
	}
	if err := a.store.SetSharedAbout(r.Context(), p.ID, u.ID, about); err != nil {
		a.fail(w, r, u, err, path)
		return
	}
	query := url.Values{"panel": {"admin"}, "about": {"saved"}}
	if thread := r.URL.Query().Get("thread"); revisionID(thread) {
		query.Set("thread", thread)
	}
	http.Redirect(w, r, path+"?"+query.Encode(), http.StatusSeeOther)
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
