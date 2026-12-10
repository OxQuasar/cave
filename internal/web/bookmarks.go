package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/store"
)

const personalLinksPath = personalPath + "/links"

type linksView struct {
	Bookmarks []store.Bookmark
	Pending   store.Bookmark
}

func (a *app) personalLinks(w http.ResponseWriter, r *http.Request, u store.User) {
	a.renderLinks(w, r, u, http.StatusOK, "", store.Bookmark{})
}

func (a *app) renderLinks(w http.ResponseWriter, r *http.Request, u store.User, status int, message string, pending store.Bookmark) {
	links, err := a.store.Bookmarks(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, status, "personalLinks", view{Title: requestLanguage(r).T("Links", "链接"), User: u,
		PersonalTab: "links", Back: personalLinksPath, Message: message, Data: linksView{Bookmarks: links, Pending: pending}})
}

func (a *app) saveBookmark(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	var b store.Bookmark
	if raw := r.PathValue("bookmarkID"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			a.fail(w, r, u, store.ErrNotFound, personalLinksPath)
			return
		}
		b.ID = id
	}
	invalid := lang.T("Enter a web address such as example.com and an optional title of up to 120 characters.", "请输入网址（例如 example.com），标题可选，最多 120 个字符。")
	if !readForm(w, r) {
		a.renderLinks(w, r, u, http.StatusBadRequest, invalid, b)
		return
	}
	var err error
	if b.ID != 0 && r.PostForm.Get("action") == "remove" {
		err = a.store.RemoveBookmark(r.Context(), u.ID, b.ID)
	} else {
		b.URL = strings.TrimSpace(r.PostForm.Get("url"))
		b.Title = strings.Join(strings.Fields(r.PostForm.Get("title")), " ")
		b.Public = r.PostForm.Get("public") == "yes"
		address, ok := normalizeBookmarkURL(b.URL)
		if !ok || (b.Title != "" && !validText(b.Title, 120)) {
			a.renderLinks(w, r, u, http.StatusBadRequest, invalid, b)
			return
		}
		b.URL = address
		if b.ID == 0 {
			err = a.store.AddBookmark(r.Context(), u.ID, b)
		} else {
			err = a.store.EditBookmark(r.Context(), u.ID, b)
		}
	}
	if errors.Is(err, store.ErrBookmarkLimit) {
		a.renderLinks(w, r, u, http.StatusConflict, lang.T("Your shelf is full. Remove a link before adding another.", "链接收藏已满。请先移除一个链接。"), b)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, personalLinksPath)
		return
	}
	http.Redirect(w, r, personalLinksPath, http.StatusSeeOther)
}

// Bookmarks are ordinary links, not embeds. Cave never fetches their URLs.
func normalizeBookmarkURL(raw string) (string, bool) {
	const maxBytes = 2048
	if len(raw) > maxBytes || !utf8.ValidString(raw) || strings.ContainsRune(raw, '\\') || strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.Scheme == "" {
		raw = "https://" + raw
		u, err = url.Parse(raw)
		// Infer HTTPS for a bare domain, not for relative paths or single words.
		if err != nil || !strings.Contains(strings.TrimSuffix(u.Hostname(), "."), ".") {
			return "", false
		}
	}
	if len(raw) > maxBytes || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	return raw, true
}

// BookmarkForm keeps the stored link as the destination while showing an attempted edit.
func (v linksView) BookmarkForm(b store.Bookmark) store.Bookmark {
	if b.ID == v.Pending.ID {
		return v.Pending
	}
	return b
}
