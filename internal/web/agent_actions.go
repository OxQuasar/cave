package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) agentDraftAction(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	var in struct {
		agentTargetInput
		RevisionID   string          `json:"revision_id"`
		Precondition json.RawMessage `json:"precondition"`
	}
	if !agentInput(w, r, 1024, &in) {
		return
	}
	firstPublication := in.Precondition != nil
	if firstPublication {
		var value string
		if r.Pattern != "POST /api/agent/submit" || json.Unmarshal(in.Precondition, &value) != nil || value != "first_publication" {
			http.Error(w, `Only submit accepts the precondition "first_publication"`, http.StatusBadRequest)
			return
		}
	}
	if !revisionID(in.RevisionID) {
		http.Error(w, "Expected a revision UUID", http.StatusBadRequest)
		return
	}
	target, ok := in.target(w)
	if !ok {
		return
	}
	switch r.Pattern {
	case "POST /api/agent/save":
		d, err := a.store.AgentSaveDraft(r.Context(), hash, target, in.RevisionID)
		if err != nil {
			a.agentError(w, err)
			return
		}
		agentJSON(w, map[string]string{"status": "saved_privately", "revision_id": d.HeadID})
	case "POST /api/agent/prepare-submission":
		d, err := a.store.AgentPrepareSubmission(r.Context(), hash, target, in.RevisionID)
		if err != nil {
			a.agentError(w, err)
			return
		}
		q := url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}, "owner_id": {d.UserID}}
		agentJSON(w, map[string]string{"status": "confirmation_required", "confirmation_url": a.origin + submissionPath(d.PageID) + "?" + q.Encode()})
	case "POST /api/agent/submit":
		p, err := a.store.AgentSubmitDraft(r.Context(), hash, target, in.RevisionID, firstPublication)
		if err != nil {
			a.agentError(w, err)
			return
		}
		agentJSON(w, map[string]string{"status": p.Status, "proposal_id": p.ID, "candidate_id": p.CandidateID,
			"proposal_url": a.origin + reviewPath(p.PageID) + "/" + p.ID})
	default:
		http.NotFound(w, r)
	}
}

func (a *app) agentApproveProposal(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	var in struct {
		agentTargetInput
		ProposalID  string `json:"proposal_id"`
		CandidateID string `json:"candidate_id"`
	}
	if !agentInput(w, r, 1024, &in) {
		return
	}
	if !revisionID(in.ProposalID) || !revisionID(in.CandidateID) {
		http.Error(w, "Expected proposal and candidate UUIDs", http.StatusBadRequest)
		return
	}
	target, ok := in.target(w)
	if !ok {
		return
	}
	if err := a.store.AgentApproveProposal(r.Context(), hash, target, in.ProposalID, in.CandidateID); err != nil {
		a.agentError(w, err)
		return
	}
	agentJSON(w, map[string]string{"status": "approved_and_published", "proposal_id": in.ProposalID, "candidate_id": in.CandidateID})
}

func submissionPath(pageID string) string { return "/pages/" + pageID + "/draft/submission" }

type submissionView struct {
	PageTitle, Back, Preview, Action string
	Draft                            store.Draft
	Unpublished                      bool
}

// Both chat and paired agents prepare the same exact-revision confirmation.
// GET never submits. Only the signed-in owner can confirm with a same-origin POST.
func (a *app) draftSubmission(w http.ResponseWriter, r *http.Request, u store.User) {
	pageID := r.PathValue("pageID")
	if !revisionID(pageID) {
		a.fail(w, r, u, store.ErrNotFound, "/directory")
		return
	}
	fields := r.URL.Query()
	if r.Method == http.MethodPost {
		if !readForm(w, r) {
			a.problem(w, r, http.StatusBadRequest, u, "Invalid submission form.", "/directory")
			return
		}
		fields = r.PostForm
	}
	if len(fields["owner_id"]) != 1 || fields.Get("owner_id") != u.ID {
		a.fail(w, r, u, store.ErrForbidden, "/directory")
		return
	}
	d := store.Draft{PageID: pageID, UserID: u.ID, BaseID: fields.Get("base_id"), HeadID: fields.Get("head_id")}
	if len(fields["base_id"]) != 1 || len(fields["head_id"]) != 1 || !revisionID(d.BaseID) || !revisionID(d.HeadID) {
		a.problem(w, r, http.StatusBadRequest, u, "Select a valid base and draft revision.", "/directory")
		return
	}
	p, err := a.store.CheckDraftSubmission(r.Context(), d)
	if errors.Is(err, store.ErrForbidden) {
		err = store.ErrNotFound
	}
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := draftPath(p, "")
	if r.Method == http.MethodPost {
		var proposal store.Proposal
		err := a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
			var err error
			proposal, err = a.store.Submit(r.Context(), d)
			return err
		})
		if err != nil {
			a.fail(w, r, u, err, back)
			return
		}
		http.Redirect(w, r, reviewPath(p.ID)+"/"+proposal.ID, http.StatusSeeOther)
		return
	}
	title := requestLanguage(r).T("Confirm submission", "确认提交")
	a.render(w, r, http.StatusOK, "draftSubmission", view{Title: title, User: u,
		Data: submissionView{PageTitle: p.Title, Back: back, Preview: a.revisionURL(p.ID, d.HeadID), Action: submissionPath(p.ID), Draft: d, Unpublished: p.IsUnpublished()}})
}
