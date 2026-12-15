package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

const proposalCommentPageSize = 20

var errProposalInput = errors.New("invalid proposal discussion form")

type proposalDiscussionView struct {
	Path, Query, Newer, Older string
	Liked                     bool
	Comments                  []store.ProposalComment
}

func (v proposalDiscussionView) Action(suffix string) string { return v.Path + suffix + v.Query }

func (a *app) loadProposalDiscussion(r *http.Request, proposal store.Proposal, u store.User, reviewURL string) (proposalDiscussionView, error) {
	path, query, hasQuery := strings.Cut(reviewURL, "?")
	v := proposalDiscussionView{Path: path}
	if hasQuery {
		v.Query = "?" + query
	}
	ctx := r.Context()
	if u.Approved {
		var err error
		v.Liked, err = a.store.ProposalLiked(ctx, proposal.ID, u.ID)
		if err != nil {
			return v, err
		}
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("comments"), 10, 31)
	if err != nil || offset < 0 || offset%proposalCommentPageSize != 0 {
		offset = 0
	}
	comments, err := a.store.ProposalCommentsForViewer(ctx, proposal.PageID, proposal.ID, proposalViewerID(u), proposalCommentPageSize+1, int(offset))
	if err != nil {
		return v, err
	}
	commentPage := func(n int64) string {
		q, _ := url.ParseQuery(query)
		q.Set("comments", strconv.FormatInt(n, 10))
		return path + "?" + q.Encode() + "#discussion"
	}
	if offset > 0 {
		v.Newer = commentPage(offset - proposalCommentPageSize)
	}
	if len(comments) > proposalCommentPageSize {
		v.Older = commentPage(offset + proposalCommentPageSize)
		comments = comments[:proposalCommentPageSize]
	}
	v.Comments = comments
	return v, nil
}

func (a *app) proposalLike(w http.ResponseWriter, r *http.Request, u store.User) {
	a.proposalDiscussionPost(w, r, u, func(pageID, proposalID, back string) error {
		lang := requestLanguage(r)
		if !readForm(w, r) || len(r.PostForm["like"]) != 1 || (r.PostForm.Get("like") != "yes" && r.PostForm.Get("like") != "no") {
			a.problem(w, r, http.StatusBadRequest, u, lang.T("Choose Like or Unlike.", "请选择点赞或取消点赞。"), back)
			return errProposalInput
		}
		return a.store.SetProposalLike(r.Context(), pageID, proposalID, u.ID, r.PostForm.Get("like") == "yes")
	})
}

func (a *app) proposalComment(w http.ResponseWriter, r *http.Request, u store.User) {
	a.proposalDiscussionPost(w, r, u, func(pageID, proposalID, back string) error {
		lang := requestLanguage(r)
		if !readForm(w, r) || len(r.PostForm["body"]) != 1 || !validText(strings.TrimSpace(r.PostForm.Get("body")), 2000) {
			a.problem(w, r, http.StatusBadRequest, u, lang.T("Enter a comment of up to 2,000 characters.", "请输入不超过 2,000 字符的评论。"), back)
			return errProposalInput
		}
		return a.store.AddProposalComment(r.Context(), pageID, proposalID, u.ID, strings.TrimSpace(r.PostForm.Get("body")))
	})
}

func (a *app) hideProposalComment(w http.ResponseWriter, r *http.Request, u store.User) {
	a.proposalDiscussionPost(w, r, u, func(pageID, proposalID, _ string) error {
		commentID := r.PathValue("commentID")
		if !revisionID(commentID) {
			return store.ErrNotFound
		}
		return a.store.HideProposalComment(r.Context(), pageID, proposalID, commentID, u.ID)
	})
}

func (a *app) proposalDiscussionPost(w http.ResponseWriter, r *http.Request, u store.User, save func(pageID, proposalID, back string) error) {
	pageID, proposalID := r.PathValue("pageID"), r.PathValue("proposalID")
	if !revisionID(pageID) || !revisionID(proposalID) {
		a.fail(w, r, u, store.ErrNotFound, "/directory")
		return
	}
	p, err := a.communityPage(r, pageID, u)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back, _ := proposalNavigation(r, p, proposalID)
	back += "#discussion"
	if err := save(pageID, proposalID, back); err != nil {
		if err != errProposalInput {
			a.fail(w, r, u, err, back)
		}
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
