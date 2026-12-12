package nexus

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/Telesphorepo/Telesphorepo/internal/httpx"
	"github.com/Telesphorepo/Telesphorepo/internal/repos"
	"github.com/Telesphorepo/Telesphorepo/internal/route"
	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

const nexusPrefix = "/repository/"

// Redirects is the single server-wide switch for post-migration Nexus 3 URL rewrites:
// independent of migrated Nexus sources so downloads keep working indefinitely for clients
// that still request /repository/<name>/... after migration.
var Redirects = settings.Bool(&settings.Def{
	Key:     "nexus.redirects",
	Default: "false",
	Label:   "Serve Nexus download URLs",
	Help:    "After migrating from Nexus, rewrite /repository/<name>/... download requests to the matching repository (or repository redirect) here so builds that have not updated their URLs keep working indefinitely. Read-only (GET and HEAD); publishing always uses this server's own addresses.",
})

// redirectRoute handles /repository/... on the server's own host.
func (m *mod) redirectRoute(rt *route.Router) route.Handler {
	return func(w http.ResponseWriter, r *http.Request, _ *route.Call) {
		m.serveRedirect(w, r, rt.Dispatch)
	}
}

// serveRedirect rewrites GET or HEAD /repository/<name>/<rest> internally to
// /<format>/<name>/<rest> and dispatches it through the route table so the target format's
// policy, access engine, groups, proxies and repository redirects all apply identically.
func (m *mod) serveRedirect(w http.ResponseWriter, r *http.Request, dispatch func(http.ResponseWriter, *http.Request)) {
	if !Redirects.Get(m.h.Settings.Current()) {
		httpx.Error(w, r, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		httpx.Error(w, r, http.StatusMethodNotAllowed, "Nexus URL redirects only serve downloads; publish to this repository's address on this server")
		return
	}
	trimmed, ok := strings.CutPrefix(r.URL.Path, nexusPrefix)
	if !ok {
		httpx.Error(w, r, http.StatusNotFound, "not found")
		return
	}
	name, rest, hasSlash := strings.Cut(trimmed, "/")
	if !hasSlash || name == "" {
		httpx.Error(w, r, http.StatusNotFound, "not found")
		return
	}
	repo, err := m.h.Repos.ByName(r.Context(), name)
	switch {
	case errors.Is(err, repos.ErrNotFound):
		httpx.Error(w, r, http.StatusNotFound, "not found")
		return
	case err != nil:
		route.Fail(w, r, err)
		return
	case !m.h.API.RepoRooted(repo.Format):
		httpx.Error(w, r, http.StatusNotFound, "not found")
		return
	}

	prefix := "/" + repo.Format + "/" + name
	base := m.h.API.BaseURL(r) + nexusPrefix + name
	rr := route.WithRepoBase(r, base)
	u := *r.URL
	u.Path = prefix + "/" + rest
	if r.URL.RawPath != "" {
		if rawRest, ok := rawTailAfterTwoSegments(r.URL.RawPath); ok {
			u.RawPath = prefix + "/" + rawRest
		} else {
			u.RawPath = ""
		}
	}
	rr.URL = &u

	rw := &redirectWriter{
		ResponseWriter: w,
		fromRepo:       "/" + repo.Format + "/" + repo.Name + "/",
		fromName:       prefix + "/",
		to:             nexusPrefix + name + "/",
	}
	dispatch(rw, rr)
}

// rawTailAfterTwoSegments returns everything after "/<seg1>/<seg2>/" in rawPath, preserving
// percent-encoding in the tail (e.g. scoped npm packages like "@scope%2fpkg").
func rawTailAfterTwoSegments(rawPath string) (string, bool) {
	s, ok := strings.CutPrefix(rawPath, "/")
	if !ok {
		return "", false
	}
	_, afterFirst, ok := strings.Cut(s, "/")
	if !ok {
		return "", false
	}
	_, tail, ok := strings.Cut(afterFirst, "/")
	return tail, ok
}

// redirectWriter rewrites relative Location headers under /<format>/<repo>/ back to
// /repository/<name>/ (for example PyPI's redirect from /simple to /simple/), leaving external
// Locations such as S3 presigned redirects untouched.
type redirectWriter struct {
	http.ResponseWriter
	fromRepo string
	fromName string
	to       string
	sent     bool
}

func (w *redirectWriter) fix() {
	if w.sent {
		return
	}
	w.sent = true
	h := w.Header()
	l := h.Get("Location")
	switch {
	case strings.HasPrefix(l, w.fromRepo):
		h.Set("Location", w.to+l[len(w.fromRepo):])
	case strings.HasPrefix(l, w.fromName):
		h.Set("Location", w.to+l[len(w.fromName):])
	}
}

func (w *redirectWriter) WriteHeader(code int) { w.fix(); w.ResponseWriter.WriteHeader(code) }

func (w *redirectWriter) Write(b []byte) (int, error) { w.fix(); return w.ResponseWriter.Write(b) }

func (w *redirectWriter) ReadFrom(r io.Reader) (int64, error) {
	w.fix()
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(w.ResponseWriter, r)
}

func (w *redirectWriter) Flush() { w.fix(); http.NewResponseController(w.ResponseWriter).Flush() }

func (w *redirectWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
