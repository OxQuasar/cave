package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

type rebaseView struct {
	Draft                              store.Draft
	Plan                               store.DraftMerge
	Action, Back, ThreadID, Notice     string
	Receipt, AISettings                string
	Chat                               rebaseChatState
	Choices                            []mergeChoice
	DraftFrame, LiveFrame, ResultFrame pageFrame
	CanPreview                         bool
}

type mergeChoice struct {
	Path         string
	Number       int
	Choice, Text string
	CanSuggest   bool
}

// Bind save to the exact choices the member previewed, without trusting
// browser form serialization or creating a revision before they approve it.
func mergeReceipt(session sessionInfo, d store.Draft, live string, resolutions map[string]draft.File) string {
	data, _ := json.Marshal(resolutions)
	mac := hmac.New(sha256.New, session.hash[:])
	mac.Write([]byte("cave:rebase:" + d.PageID + ":" + d.BaseID + ":" + d.HeadID + ":" + live + ":"))
	mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *app) rebaseFrames(p store.Page, d store.Draft, live string, lang language) (mine, latest pageFrame) {
	frame := func(id, title string) pageFrame {
		link := ""
		if a.config.PreviewLink != nil {
			link = a.config.PreviewLink(p.ID, id)
		}
		f := newPageFrame(p, link, title)
		f.Storage = false
		return f
	}
	return frame(d.HeadID, lang.T("Your draft", "你的草稿")), frame(live, lang.T("Latest published", "最新发布版本"))
}

func (a *app) rebaseDraft(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil || p.Kind != "shared" {
		if err == nil {
			err = store.ErrNotFound
		}
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := draftPath(p, "")
	r.Body = http.MaxBytesReader(w, r.Body, 3*draft.MaxBytes+(256<<10))
	if r.ParseForm() != nil {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid rebase form.", back)
		return
	}
	t, err := a.pageThread(r, p.ID, u, r.PostForm.Get("thread_id"))
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	back = draftPath(p, t.ID)
	settings, _ := url.Parse(back)
	settingsQuery := settings.Query()
	settingsQuery.Set("panel", "settings")
	settings.RawQuery = settingsQuery.Encode()
	d := store.Draft{PageID: p.ID, UserID: u.ID, BaseID: r.PostForm.Get("base_id"), HeadID: r.PostForm.Get("head_id")}
	live := r.PostForm.Get("live_id")
	if !revisionID(d.BaseID) || !revisionID(d.HeadID) || !revisionID(live) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid rebase revisions.", back)
		return
	}
	lang, action := requestLanguage(r), r.PostForm.Get("action")
	if action == "chat-status" {
		chat, err := a.rebaseChatAvailability(r, u, p.ID)
		if err != nil {
			a.fail(w, r, u, err, back)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(chat)
		return
	}
	plan, err := a.store.RebaseDraft(r.Context(), d, live, false, nil)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	v := rebaseView{Draft: d, Plan: plan, Action: "/pages/" + p.ID + "/draft/rebase", Back: back, ThreadID: t.ID,
		AISettings: settings.String(), CanPreview: a.config.CandidateLink != nil}
	v.DraftFrame, v.LiveFrame = a.rebaseFrames(p, d, live, lang)
	if action == "frames" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"draft": v.DraftFrame.URL, "live": v.LiveFrame.URL})
		return
	}
	if action == "suggest" {
		i, err := strconv.Atoi(r.PostForm.Get("file"))
		if err != nil || i < 0 || i >= len(plan.Conflicts) {
			http.Error(w, "Invalid conflict", http.StatusBadRequest)
			return
		}
		a.suggestMerge(w, r, u, p, t, plan, i)
		return
	}
	resolutions := make(map[string]draft.File, len(plan.Conflicts))
	for i, c := range plan.Conflicts {
		field := strconv.Itoa(i)
		choice, text := r.PostForm.Get("choice-"+field), r.PostForm.Get("text-"+field)
		switch choice {
		case "draft":
			resolutions[c.Path] = c.Draft
		case "live":
			resolutions[c.Path] = c.Live
		case "edit":
			// Normalize the same way for browser and native form submissions.
			text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
			resolutions[c.Path] = draft.File{Text: text, Exists: true}
		}
		v.Choices = append(v.Choices, mergeChoice{Path: c.Path, Number: i, Choice: choice, Text: text, CanSuggest: mergeSuggestible(c)})
	}
	status := http.StatusOK
	if action == "apply" && v.CanPreview && len(plan.Conflicts) != 0 && len(resolutions) == len(plan.Conflicts) {
		expected := mergeReceipt(requestSession(r), d, live, resolutions)
		if !hmac.Equal([]byte(r.PostForm.Get("receipt")), []byte(expected)) {
			v.Notice = lang.T("Preview the current choices before saving. Your draft is unchanged.", "请预览当前选项后再保存。草稿未更改。")
			a.renderRebase(w, r, u, v, http.StatusUnprocessableEntity)
			return
		}
	}
	if action == "preview" || action == "apply" || len(plan.Conflicts) == 0 {
		if action == "preview" {
			if !v.CanPreview {
				http.Error(w, lang.T("Preview unavailable.", "预览暂不可用。"), http.StatusServiceUnavailable)
				return
			}
			var preview store.DraftMerge
			preview, err = a.store.PreviewRebase(r.Context(), d, live, resolutions)
			if err == nil {
				link := a.config.CandidateLink(p.ID, *preview.Candidate)
				v.Receipt = mergeReceipt(requestSession(r), d, live, resolutions)
				v.ResultFrame = newPageFrame(p, link, lang.T("Combined preview", "合并结果预览"))
				v.ResultFrame.Storage = false
				if r.Header.Get("Accept") == "application/json" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]string{"url": link, "receipt": v.Receipt})
					return
				}
			}
		} else {
			_, err = a.store.RebaseDraft(r.Context(), d, live, true, resolutions)
			if err == nil {
				sep := "?"
				if strings.Contains(back, "?") {
					sep = "&"
				}
				http.Redirect(w, r, back+sep+"notice=rebased", http.StatusSeeOther)
				return
			}
		}
		switch {
		case err == nil:
		case errors.Is(err, store.ErrMergeResolution):
			v.Notice = lang.T("Choose a resolution for every file. Your draft is unchanged.", "请为每个冲突文件选择解决方式。草稿未更改。")
		case errors.Is(err, store.ErrMergeSize), errors.Is(err, store.ErrImageLimit):
			v.Notice = lang.T("The result exceeds Cave’s limits or has incompatible file paths. Your draft is unchanged.", "合并结果超出限制或文件路径冲突。草稿未更改。")
		default:
			a.fail(w, r, u, err, back)
			return
		}
		if err != nil {
			status = http.StatusUnprocessableEntity
			if r.Header.Get("Accept") == "application/json" {
				http.Error(w, v.Notice, status)
				return
			}
		}
	}
	a.renderRebase(w, r, u, v, status)
}

func (a *app) renderRebase(w http.ResponseWriter, r *http.Request, u store.User, v rebaseView, status int) {
	lang := requestLanguage(r)
	back := v.Back
	if len(v.Choices) != 0 {
		var err error
		v.Chat, err = a.rebaseChatAvailability(r, u, v.Draft.PageID)
		if err != nil {
			a.fail(w, r, u, err, back)
			return
		}
	}
	a.render(w, r, status, "rebase", view{Title: lang.T("Rebase draft", "草稿变基"), User: u, Data: v})
}
