package web

import "github.com/OxQuasar/cave/internal/store"

// pageFrame is the same document surface in editors, review and publication.
// Only the trusted shell decides which actions and storage scope are exposed.
type pageFrame struct {
	URL, Title, PageID, Drafter, Base string
	Projects, Members, Forum          string
	Available, Draft, Storage         bool
}

func newPageFrame(p store.Page, url, title string) pageFrame {
	return pageFrame{URL: url, Title: title, PageID: p.ID, Available: url != "", Storage: true}
}

func (f pageFrame) withActions(p store.Page) pageFrame {
	if p.HasProjectBoard() {
		path := sharedPath(p.Slug)
		f.Projects, f.Members = path+"/projects", path+"/join"
	} else if p.Kind == "shared" && p.Slug == store.ForumSlug {
		f.Forum = forumPath + "/discussions"
	}
	return f
}

func (f pageFrame) withDraft(d store.Draft, available bool) pageFrame {
	f.Available, f.Draft, f.Drafter = available, true, d.UserID
	return f
}

func (v reviewView) Frame(lang language) pageFrame {
	f := newPageFrame(v.Page, v.PreviewURL, lang.T("Pinned proposal preview", "已提交的提案预览")).withActions(v.Page)
	f.Storage = false
	return f
}

func (v forumView) Frame(lang language) pageFrame {
	if v.Workspace.Editing {
		return v.Workspace.Editor.Frame()
	}
	return newPageFrame(v.Page, v.LiveURL, lang.T("Forum", "论坛")).withActions(v.Page)
}

func (v editorView) Frame() pageFrame {
	title := v.Lang.T("Current draft preview", "当前草稿预览")
	if v.Home() {
		title = v.Lang.T("Your private page preview", "你的私人主页预览")
	}
	f := newPageFrame(v.Page, v.PreviewURL, title).withActions(v.Page).withDraft(v.Draft, v.PreviewSite != "")
	if v.Page.Kind == "shared" {
		f.Base = v.Draft.BaseID
	}
	return f
}
