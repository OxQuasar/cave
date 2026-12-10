package web

import (
	"archive/zip"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

func sourcePath(pageID, version string) string {
	return "/pages/" + pageID + "/source/" + version
}

func (a *app) downloadSource(w http.ResponseWriter, r *http.Request, u store.User) {
	id, version := r.PathValue("pageID"), r.PathValue("version")
	if !revisionID(id) || (version != "draft" && version != "published") {
		a.fail(w, r, u, store.ErrNotFound, personalPath)
		return
	}
	ctx := r.Context()
	slug, rev, err := a.store.PageSource(ctx, id, u.ID, version == "draft")
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	images, err := a.store.RevisionImagePaths(ctx, rev.PageID, rev.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	// Source and images come from one immutable revision. Check archive paths
	// before sending headers, and stream the blobs one at a time.
	names := slices.Sorted(maps.Keys(rev.Files))
	for _, name := range names {
		if !draft.ValidPath(name) {
			a.invalidArchive(w, r, u)
			return
		}
	}
	for _, name := range images {
		if !store.ValidImagePath(name) {
			a.invalidArchive(w, r, u)
			return
		}
		// An uploaded image can't also be a directory in the ZIP.
		if i, _ := slices.BinarySearch(names, name+"/"); i < len(names) && strings.HasPrefix(names[i], name+"/") {
			a.invalidArchive(w, r, u)
			return
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": slug + "-" + version + ".zip"}))
	if r.Method == http.MethodHead {
		return
	}
	if err := a.writeSourceZip(w, r, rev, names, images); err != nil {
		if ctx.Err() == nil {
			a.config.Log.Error("stream page source ZIP", "page", id, "error", err)
		}
		// Never finish a partial archive with a success response.
		panic(http.ErrAbortHandler)
	}
}

func (a *app) invalidArchive(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	a.problem(w, r, http.StatusConflict, u, lang.T("The page contains conflicting or invalid file paths.", "页面中存在冲突或无效的文件路径。"), personalPath)
}

func (a *app) writeSourceZip(w io.Writer, r *http.Request, rev store.Revision, names, images []string) error {
	archive := zip.NewWriter(w)
	for _, name := range names {
		if err := r.Context().Err(); err != nil {
			return err
		}
		file, err := archive.Create(name)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(file, rev.Files[name]); err != nil {
			return err
		}
	}
	for _, name := range images {
		_, body, err := a.store.RevisionImage(r.Context(), rev.PageID, rev.ID, name)
		if err != nil {
			return err
		}
		file, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err := file.Write(body); err != nil {
			return err
		}
	}
	return archive.Close()
}
