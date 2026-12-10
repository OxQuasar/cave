package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	communityLoginPrefix = "community:"
	membershipAnchor     = "#community-membership"
)

// Only a typed community slug, never a caller-supplied URL, can continue from
// sign-in or onboarding to a community's join screen.
func communityLoginDestination(next string) string {
	prefix, slug, ok := strings.Cut(next, ":")
	if !ok || slug == store.ForumSlug || !dnsLabel.MatchString(slug) {
		return ""
	}
	switch prefix {
	case "community":
		return sharedPath(slug) + "/join"
	case "projects":
		return sharedPath(slug)
	default:
		return ""
	}
}

type communityMembersView struct {
	Page                       store.Page
	Path, Continue, Prev, Next string
	Members                    []store.CommunityMember
	Joined, Admin, AdminPaused bool
	Offset                     int
}

func (a *app) communityMembers(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := sharedPath(p.Slug)
	offset := profileOffset(r)
	members, err := a.store.CommunityMembers(r.Context(), p.ID, usersPerPage+1, offset)
	if err != nil {
		a.fail(w, r, u, err, path)
		return
	}
	next := communityLoginPrefix + p.Slug
	v := communityMembersView{Page: p, Path: path, Members: members[:min(len(members), usersPerPage)], Offset: offset}
	v.Prev, v.Next = profilePage(path+"/members", offset, len(members) > usersPerPage)
	switch {
	case u.Approved:
		v.Joined, v.Admin, err = a.store.CommunityMembership(r.Context(), p.ID, u.ID)
		if err != nil {
			a.fail(w, r, u, err, path)
			return
		}
		if v.Admin {
			_, err := a.store.ActiveDeletion(r.Context(), p.ID, u.ID)
			v.AdminPaused = err == nil
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, u, err, path)
				return
			}
		}
	case u.ID != "":
		v.Continue = withLoginNext(entryPath, next)
	default:
		v.Continue = loginPath(next)
	}
	title := p.Title + " · " + requestLanguage(r).T("Members", "成员")
	a.render(w, r, http.StatusOK, "communityMembers", view{Title: title, User: u, Data: v})
}

func (a *app) communityJoin(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	http.Redirect(w, r, sharedPath(p.Slug)+"/members"+membershipAnchor, http.StatusSeeOther)
}

func (a *app) changeCommunityMembership(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := sharedPath(p.Slug) + "/members"
	if !readForm(w, r) || len(r.PostForm["action"]) != 1 {
		a.invalidCommunityMembership(w, r, u, back)
		return
	}
	action := r.PostForm.Get("action")
	if action != "join" && action != "leave" {
		a.invalidCommunityMembership(w, r, u, back)
		return
	}
	if err := a.store.SetCommunityMembership(r.Context(), p.ID, u.ID, action == "join"); errors.Is(err, store.ErrInviteOnly) {
		a.problem(w, r, http.StatusForbidden, u, requestLanguage(r).T("This community is invite-only. If you have an invitation, accept it in Notifications.", "此社区仅限受邀加入。如已收到邀请，请在通知中接受。"), back)
		return
	} else if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back+membershipAnchor, http.StatusSeeOther)
}

func (a *app) invalidCommunityMembership(w http.ResponseWriter, r *http.Request, u store.User, back string) {
	a.problem(w, r, http.StatusBadRequest, u, requestLanguage(r).T("Invalid membership form.", "成员表单无效。"), back)
}
