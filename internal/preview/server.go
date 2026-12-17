// Package preview serves generated files on an isolated, untrusted origin.
package preview

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/postboard"
	"github.com/OxQuasar/cave/internal/store"
)

// Source supplies page metadata, immutable snapshots and public page data.
// Only Server decides which page and snapshot to read for an HTTP request.
type Source interface {
	GetPage(context.Context, string) (store.Page, error)
	GetPageBySlug(context.Context, string) (store.Page, error)
	Revision(context.Context, string, string) (store.Revision, error)
	RevisionImage(context.Context, string, string, string) (string, []byte, error)
	CommunityMembers(context.Context, string, int, int) ([]store.CommunityMember, error)
	PublicProfile(context.Context, string) (store.Profile, error)
	PublicBookmarks(context.Context, string) ([]store.Bookmark, error)
	PostBoard(context.Context, store.Page, string) (postboard.Board, error)
	PublicPagePosts(context.Context, string, string, int, int) ([]store.PagePost, error)
}

// Server is the root handler for the dedicated preview listener.
type Server struct {
	source        Source
	origin, host  string
	appOrigin     string
	policy        string
	storageScript string
	dataScript    string
	key           []byte
	now           func() time.Time
	candidates    candidates
}

//go:embed frame-fit.js
var frameFitScript string

const basePolicy = "sandbox allow-scripts; default-src 'none'; base-uri 'none'; " +
	"form-action 'none'; object-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; webrtc 'block'; frame-ancestors "

// New accepts root HTTP(S) origins on different hostnames and a dedicated
// HMAC key of at least 32 bytes. HTTP origins are intended for local testing.
func New(source Source, appURL, previewURL string, key []byte) (*Server, error) {
	if source == nil || len(key) < sha256.Size {
		return nil, errors.New("preview requires a source and a key of at least 32 bytes")
	}
	app, err := parseOrigin(appURL)
	if err != nil {
		return nil, fmt.Errorf("app origin: %w", err)
	}
	preview, err := parseOrigin(previewURL)
	if err != nil {
		return nil, fmt.Errorf("preview origin: %w", err)
	}
	if app.Hostname() == preview.Hostname() {
		return nil, errors.New("app and preview require different hostnames; cookies are not isolated by port")
	}
	if app.Scheme == "https" && preview.Scheme != "https" {
		return nil, errors.New("an HTTPS app requires an HTTPS preview origin")
	}
	return &Server{
		source: source, origin: preview.String(), host: preview.Host, appOrigin: app.String(), policy: basePolicy + app.String(),
		storageScript: "((appOrigin) => {\n" + storageClient + "\n})(" + strconv.Quote(app.String()) + ");\n",
		dataScript:    "((appOrigin) => {\n" + dataClient + "\n})(" + strconv.Quote(app.String()) + ");\n",
		key:           append([]byte(nil), key...), now: time.Now,
	}, nil
}

var (
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	slug     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Only accept authorities safe to interpolate as single CSP source expressions.
// Use DNS names for CSP matching, with 127.0.0.1 available for local development.
func parseOrigin(raw string) (*url.URL, error) {
	invalid := errors.New("expected a root HTTP(S) URL with a DNS name or 127.0.0.1 and optional port")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Opaque != "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return nil, invalid
	}
	name, port, hasPort := strings.Cut(strings.ToLower(u.Host), ":")
	if name != "127.0.0.1" {
		labels := strings.Split(name, ".")
		for _, label := range labels {
			if !dnsLabel.MatchString(label) {
				return nil, invalid
			}
		}
		// Exclude alternate numeric IPv4 spellings that browsers normalize.
		if len(name) > 253 || labels[len(labels)-1][0] < 'a' {
			return nil, invalid
		}
	}
	host := name
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, invalid
		}
		if !(u.Scheme == "http" && n == 80 || u.Scheme == "https" && n == 443) {
			host += ":" + strconv.FormatUint(n, 10)
		}
	}
	return &url.URL{Scheme: u.Scheme, Host: host}, nil
}

// ServeHTTP resolves /p/{grant}/ and /live/{slug}/ against a single snapshot
// per request. Serve directly rather than via a path-cleaning mux.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-DNS-Prefetch-Control", "off")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), display-capture=(), payment=()")
	h.Set("Content-Security-Policy", s.policy)

	if r.Host != s.host {
		respondError(w, r, http.StatusMisdirectedRequest)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		respondError(w, r, http.StatusMethodNotAllowed)
		return
	}
	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.Opaque != "" || r.URL.RawPath != "" || !strings.HasPrefix(r.URL.Path, "/") {
		respondError(w, r, http.StatusNotFound)
		return
	}
	route, rest, _ := strings.Cut(r.URL.Path[1:], "/")
	scope, file, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || (route != "p" && route != "live" && route != "merge") {
		respondError(w, r, http.StatusNotFound)
		return
	}
	// Pin the public document and its assets to the same published revision.
	// The slug-only URL follows the current publication.
	prefixPath := "/" + route + "/" + scope + "/"
	var livePin string
	if route == "live" {
		if revision, tail, ok := strings.Cut(file, "/"); ok && uuid.MatchString(revision) {
			livePin, file = revision, tail
			prefixPath += livePin + "/"
		}
	}
	if file == "" {
		file = "index.html"
	}
	isImage := store.ValidImagePath(file)
	isHelper := file == draft.StorageScriptPath || file == draft.DataScriptPath
	dataset, isData := strings.CutPrefix(file, dataPath)
	if !isImage && !isHelper && !isData && !draft.ValidPath(file) {
		respondError(w, r, http.StatusNotFound)
		return
	}

	var pageID, revisionID string
	var page store.Page
	var candidate store.MergeCandidate
	if route != "live" {
		var ok bool
		pageID, revisionID, ok = s.verifySnapshot(route, scope)
		if !ok {
			respondError(w, r, http.StatusNotFound)
			return
		}
		if route == "merge" {
			candidate, ok = s.candidate(revisionID)
			if !ok {
				respondError(w, r, http.StatusNotFound)
				return
			}
		}
	} else {
		if !slug.MatchString(scope) {
			respondError(w, r, http.StatusNotFound)
			return
		}
		p, err := s.source.GetPageBySlug(r.Context(), scope)
		if err != nil {
			respondSourceError(w, r, err)
			return
		}
		publishedID := p.PublicRevisionID()
		if !uuid.MatchString(p.ID) || !uuid.MatchString(publishedID) || (livePin != "" && livePin != publishedID) {
			respondError(w, r, http.StatusNotFound)
			return
		}
		page, pageID, revisionID = p, p.ID, publishedID
	}

	if isData {
		// Named public data stays public. A temporary snapshot may also declare
		// a new custom board; preview it with an empty feed, not live writes.
		manifest := candidate.Files[postboard.Manifest]
		if key, ok := strings.CutPrefix(dataset, "posts/"); route == "p" && ok && postboard.ValidBoardName(key) {
			if rev, err := s.source.Revision(r.Context(), pageID, revisionID); err == nil && rev.PageID == pageID && rev.ID == revisionID {
				manifest = rev.Files[postboard.Manifest]
			}
		}
		s.serveData(w, r, page, pageID, dataset, manifest)
		return
	}
	if isHelper {
		body := s.storageScript
		if file == draft.DataScriptPath {
			body = s.dataScript
		}
		h.Set("Access-Control-Allow-Origin", "*")
		respond(w, r, http.StatusOK, contentType(".js"), body)
		return
	}
	if isImage {
		imageRevision := revisionID
		if route == "merge" {
			imageRevision = candidate.Images[file]
			if imageRevision == "" {
				respondError(w, r, http.StatusNotFound)
				return
			}
		}
		mime, body, err := s.source.RevisionImage(r.Context(), pageID, imageRevision, file)
		if err != nil {
			respondSourceError(w, r, err)
			return
		}
		respond(w, r, http.StatusOK, mime, string(body))
		return
	}
	files := candidate.Files
	if route != "merge" {
		rev, err := s.source.Revision(r.Context(), pageID, revisionID)
		if err != nil {
			respondSourceError(w, r, err)
			return
		}
		if rev.PageID == pageID && rev.ID == revisionID {
			files = rev.Files
		}
	}
	body, ok := files[file]
	if !ok {
		respondError(w, r, http.StatusNotFound)
		return
	}

	ext := path.Ext(file)
	switch ext {
	case ".html":
		// Sandbox gives the page an opaque origin. 'self' is not the asset
		// scope: use the configured origin plus the authenticated prefix.
		prefix := s.origin + prefixPath
		if route == "merge" && r.Method == http.MethodHead {
			// The rebase shell can check availability, without reading HTML.
			h.Set("Access-Control-Allow-Origin", s.appOrigin)
		}
		h.Set("Content-Security-Policy", s.policy+"; script-src 'unsafe-inline' "+prefix+
			"; style-src 'unsafe-inline' "+prefix+"; connect-src "+prefix+"; img-src "+prefix+"images/ https:")
		if route == "live" && livePin != "" && page.IsCommunity() {
			// Only framed documents get the helper. Direct readers and the saved
			// revision keep their original bytes; the sandbox is unchanged.
			h.Add("Vary", "Sec-Fetch-Dest")
			if r.Header.Get("Sec-Fetch-Dest") == "iframe" {
				body += "\n<script>((appOrigin) => {\n" + frameFitScript + "\n})(" + strconv.Quote(s.appOrigin) + ");</script>"
			}
		}
	default:
		// Opaque-origin modules (including imports) need non-credentialed
		// CORS. Only successful static asset responses are shared this way.
		h.Set("Access-Control-Allow-Origin", "*")
	}
	respond(w, r, http.StatusOK, contentType(ext), body)
}

// Keep these MIME types limited to the extensions allowed by draft.ValidPath.
func contentType(ext string) string {
	switch ext {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

func respondSourceError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrForbidden) {
		respondError(w, r, http.StatusNotFound)
		return
	}
	respondError(w, r, http.StatusServiceUnavailable)
}

func respondError(w http.ResponseWriter, r *http.Request, status int) {
	respond(w, r, status, contentType(".txt"), http.StatusText(status)+"\n")
}

func respond(w http.ResponseWriter, r *http.Request, status int, mime, body string) {
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, body)
	}
}
