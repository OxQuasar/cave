package web

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) uploadImage(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx := r.Context()
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	home := p.Kind == "personal" && r.URL.Query().Get("from") == "home"
	back := editorPath(p.ID)
	if home {
		back = personalPath
	}
	r.Body = http.MaxBytesReader(w, r.Body, store.MaxImageBytes+(16<<10))
	if err := r.ParseMultipartForm(store.MaxImageBytes + (16 << 10)); err != nil {
		a.problem(w, r, http.StatusBadRequest, u, "Choose a PNG, JPEG or GIF up to 2 MiB.", back)
		return
	}
	defer r.MultipartForm.RemoveAll()
	if id := r.PostForm.Get("return_thread"); id != "" {
		t, err := a.store.Thread(ctx, id, u.ID)
		if err == nil && t.PageID != p.ID {
			err = store.ErrNotFound
		}
		if err != nil {
			a.fail(w, r, u, err, back)
			return
		}
		back = chatPath(t.ID, home)
	}
	d := store.Draft{PageID: p.ID, UserID: u.ID, BaseID: r.PostForm.Get("expected_base"), HeadID: r.PostForm.Get("expected_head")}
	if !revisionID(d.BaseID) || !revisionID(d.HeadID) {
		a.problem(w, r, http.StatusBadRequest, u, "Reload the editor before uploading an image.", back)
		return
	}
	file, header, err := r.FormFile("image")
	if err != nil {
		a.problem(w, r, http.StatusBadRequest, u, "Choose an image to upload.", back)
		return
	}
	defer file.Close()
	if header.Size > store.MaxImageBytes {
		a.problem(w, r, http.StatusBadRequest, u, "The maximum image size is 2 MiB.", back)
		return
	}
	body, err := io.ReadAll(file)
	if err != nil {
		a.problem(w, r, http.StatusBadRequest, u, "Could not read the image.", back)
		return
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	mime := map[string]string{"png": "image/png", "jpeg": "image/jpeg", "gif": "image/gif"}[format]
	if err != nil || mime == "" || config.Width <= 0 || config.Height <= 0 || config.Width > 16_000_000/config.Height {
		a.problem(w, r, http.StatusBadRequest, u, "Choose a valid PNG, JPEG or GIF up to 16 megapixels.", back)
		return
	}
	if err := a.store.UploadDraftImage(ctx, d, mime, body); errors.Is(err, store.ErrImageLimit) {
		a.problem(w, r, http.StatusBadRequest, u, "This draft already has the maximum of 20 images.", back)
		return
	} else if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	http.Redirect(w, r, back+sep+"notice=uploaded", http.StatusSeeOther)
}
