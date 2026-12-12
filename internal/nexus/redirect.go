package nexus

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/Telesphorepo/Telesphorepo/internal/httpx"
	"github.com/Telesphorepo/Telesphorepo/internal/module"
	"github.com/Telesphorepo/Telesphorepo/internal/repos"
	"github.com/Telesphorepo/Telesphorepo/internal/route"
	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

const nexusPrefix = "/repository/"

// Settings of Nexus 3 URL redirects: independent of migrated Nexus sources so downloads keep
// working indefinitely for clients that still request /repository/<name>/... after migration.
var (
	Redirects = settings.Bool(&settings.Def{
		Key:     "nexus.redirects",
		Default: "false",
		Label:   "Serve Nexus download URLs",
		Help:    "After migrating from Nexus, rewrite /repository/<name>/... download requests to the matching repository (or repository redirect) here so builds that have not updated their URLs keep working indefinitely. Read-only (GET and HEAD); publishing always uses this server's own addresses.",
	})
	RedirectDomains = settings.List(&settings.Def{
		Key:       "nexus.redirect_domains",
		Label:     "Additional Nexus domains",
		Help:      "Old Nexus hostnames (for example nexus1.example.com) that should also serve /repository/<name>/... downloads once DNS and your reverse proxy point at this server.",
		Normalize: normalizeRedirectDomains,
		Validate:  validRedirectDomains,
	})
)

func normalizeRedirectDomains(v any) any {
	l, _ := v.([]string)
	out := make([]string, 0, len(l))
	for _, e := range l {
		out = append(out, strings.TrimSuffix(strings.ToLower(strings.TrimSpace(e)), "."))
	}
	return out
}

func validRedirectDomains(v any) error {
	seen := map[string]bool{}
	for _, h := range v.([]string) {
		switch {
		case !settings.DNSName(h):
			return fmt.Errorf("%q is not a domain name (letters, digits and hyphens in dot-separated labels, no port)", h)
		case seen[h]:
			return fmt.Errorf("%s is listed twice", h)
		}
		seen[h] = true
	}
	return nil
}

// checkRedirectDomains refuses any hostname in nexus.redirect_domains that collides with an own
// host of the server or with repo_domains.
func (m *mod) checkRedirectDomains(d *settings.Draft) {
	if m.h.HostConflict == nil {
		return
	}
	var msgs []string
	for _, host := range RedirectDomains.Get(d.Next) {
		if msg := m.h.HostConflict(d.Next, host); msg != "" {
			msgs = append(msgs, msg)
		}
	}
	if len(msgs) > 0 {
		d.Fail(RedirectDomains.Name(), strings.Join(msgs, "; "))
	}
}

// redirectRoute handles /repository/... on the server's own host.
func (m *mod) redirectRoute(rt *route.Router) route.Handler {
	return func(w http.ResponseWriter, r *http.Request, _ *route.Call) {
		m.serveRedirect(w, r, rt.Dispatch, false)
	}
}

// redirectHostHandler serves additional hostnames listed in nexus.redirect_domains. When
// nexus.redirects is off it returns false so the host check answers 421. When on, only
// /repository/... GET and HEAD requests are served; other methods answer 405 and other paths 404.
func (m *mod) redirectHostHandler() module.HostHandler {
	return module.HostHandler{
		Domains: func(s *settings.Snapshot) []string {
			return RedirectDomains.Get(s)
		},
		Serve: func(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
			if m.h == nil || !Redirects.Get(m.h.Settings.Current()) {
				return false
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				httpx.Error(w, r, http.StatusMethodNotAllowed, "Nexus URL redirects only serve downloads; publish to this repository's address on this server")
				return true
			}
			if !strings.HasPrefix(r.URL.Path, nexusPrefix) {
				httpx.Error(w, r, http.StatusNotFound, "not found")
				return true
			}
			if c := cleanNexusPath(r.URL.Path); c != r.URL.Path {
				u := &url.URL{Path: c, RawQuery: r.URL.RawQuery}
				w.Header().Set("Location", u.String())
				w.WriteHeader(http.StatusMovedPermanently)
				return true
			}
			m.serveRedirect(w, r, next.ServeHTTP, true)
			return true
		},
	}
}

// serveRedirect rewrites GET or HEAD /repository/<name>/<rest> internally to
// /<format>/<name>/<rest> and dispatches it through the route table so the target format's
// policy, access engine, groups, proxies and repository redirects all apply identically.
func (m *mod) serveRedirect(w http.ResponseWriter, r *http.Request, dispatch func(http.ResponseWriter, *http.Request), extraDomain bool) {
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
	var base string
	rr := r
	if extraDomain {
		rr = route.WithRepoDomain(rr)
		base = httpx.ClientScheme(r) + "://" + r.Host + nexusPrefix + name
	} else {
		base = m.h.API.BaseURL(r) + nexusPrefix + name
	}
	rr = route.WithRepoBase(rr, base)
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

// cleanNexusPath is the clean form of p that http.ServeMux redirects to: no empty, "." or ".."
// segment, keeping a trailing slash.
func cleanNexusPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c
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
