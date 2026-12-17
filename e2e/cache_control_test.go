//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// conditionalGet sends GET path with If-None-Match etag (and Accept accept when not "") and
// returns the status and the ETag of the answer.
func conditionalGet(t *testing.T, s *Server, path, accept, etag string, auth Auth) (int, string) {
	t.Helper()
	req := s.NewRequest(t, http.MethodGet, path, nil)
	req.Header.Set("If-None-Match", etag)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, _ := s.Do(t, req, auth)
	return resp.StatusCode, resp.Header.Get("ETag")
}

// cacheTimes are the times of the Cache-Control of a public file, in seconds.
type cacheTimes struct{ fresh, stale, fixed int64 }

// serverCacheTimes reads the settings cache.fresh, cache.stale and cache.fixed of s.
func serverCacheTimes(t *testing.T, s *Server) cacheTimes {
	t.Helper()
	items, _ := listSettings(t, s)
	sec := func(key string) int64 {
		var text string
		if err := json.Unmarshal(items[key].Value, &text); err != nil {
			t.Fatalf("setting %s: %v: %s", key, err, items[key].Value)
		}
		d, err := time.ParseDuration(text)
		if err != nil {
			t.Fatalf("setting %s: %v", key, err)
		}
		return int64(d / time.Second)
	}
	return cacheTimes{sec("cache.fresh"), sec("cache.stale"), sec("cache.fixed")}
}

// header is the Cache-Control of a public file with times c: an immutable path is fresh for
// fixed; one that can change is fresh for fresh, then served stale for stale; 0 asks every time.
func (c cacheTimes) header(immutable bool) string {
	switch {
	case immutable && c.fixed > 0:
		return fmt.Sprintf("public, max-age=%d", c.fixed)
	case immutable, c.fresh == 0 && c.stale == 0:
		return "public, no-cache"
	case c.stale == 0:
		return fmt.Sprintf("public, max-age=%d", c.fresh)
	}
	return fmt.Sprintf("public, max-age=%d, stale-while-revalidate=%d", c.fresh, c.stale)
}

// TestCacheControl: a format read of a repo that not everyone reads answers with
// Cache-Control: private (GET, HEAD and 304), so a shared cache in front of the server does not
// keep it. A public group with a private member, and a public repo or member with a read IP rule,
// count as private. A stored file of a public repo answers with public and the cache times of the
// settings (GET, HEAD and 304 alike): a path that can change (a raw path under allow) is fresh
// for cache.fresh and served stale for cache.stale, an immutable one (a Maven release, a raw path
// under deny) is fresh for cache.fixed; the repo field cache replaces any of them for its repo,
// and 0 asks every time. A rendered document (an npm packument) has no Cache-Control.
func TestCacheControl(t *testing.T) {
	t.Parallel()
	OnLocalDisk(t, func(t *testing.T, opts ServerOpts) {
		// Its own server: it changes cache.fresh, cache.stale and cache.fixed.
		s := StartServer(t, opts)
		priv, pub := RandName("cpriv"), RandName("cpub")
		mixed, open := RandName("cmix"), RandName("copen")
		files, npmRepo, pkg := RandName("craw"), RandName("cnpm"), RandName("cpkg")
		s.CreateRepo(t, priv, "maven", false, nil)
		s.CreateRepo(t, pub, "maven", true, nil)
		s.CreateGroup(t, mixed, "maven", true, []string{pub, priv})
		s.CreateGroup(t, open, "maven", true, []string{pub})
		s.CreateRepo(t, files, "raw", true, map[string]any{"overwrite": "deny",
			"rules": []map[string]string{{"match": "latest.json", "overwrite": "allow"}}})
		s.CreateRepo(t, npmRepo, "npm", true, nil)
		const user, pass = "cachereader", "cachereader-pass-1234"
		s.CreateUser(t, user, pass)
		s.SetPerms(t, priv, user, "repo.download")
		reader := Basic{user, pass}

		privJar, pubJar := "com/example/secret/1.0/secret-1.0.jar", "com/example/open/1.0/open-1.0.jar"
		privBody, pubBody := rawRandom(t, 4096), rawRandom(t, 4096)
		mavenPut(t, s, s.AdminUser, priv, privJar, privBody)
		mavenPut(t, s, s.AdminUser, pub, pubJar, pubBody)
		put := s.PublishAuth(t, s.AdminUser, files)
		for _, p := range []string{"latest.json", "builds/1/app.jar"} {
			resp, body := rawPut(t, s, "/raw/"+files+"/"+p, rawRandom(t, 512), put)
			rawWantStatus(t, resp, body, http.StatusCreated)
		}
		gfNPMPublish(t, s, npmRepo, pkg, "1.0.0")

		check := func(t *testing.T, what, path string, auth Auth, want string) {
			t.Helper()
			resp, body := s.Do(t, s.NewRequest(t, http.MethodHead, path, nil), auth)
			etag := resp.Header.Get("ETag")
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != want || etag == "" {
				t.Fatalf("HEAD %s: status %d, Cache-Control %q, ETag %q, want 200, %q and an ETag: %s", what, resp.StatusCode, resp.Header.Get("Cache-Control"), etag, want, body)
			}
			req := s.NewRequest(t, http.MethodGet, path, nil)
			req.Header.Set("If-None-Match", etag)
			resp, body = s.Do(t, req, auth)
			if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Cache-Control") != want {
				t.Fatalf("conditional GET %s: status %d, Cache-Control %q, want 304 and %q: %s", what, resp.StatusCode, resp.Header.Get("Cache-Control"), want, body)
			}
			resp, body = s.Do(t, s.NewRequest(t, http.MethodGet, path, nil), auth)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != want {
				t.Fatalf("GET %s: status %d, Cache-Control %q, want 200 and %q: %.200s", what, resp.StatusCode, resp.Header.Get("Cache-Control"), want, body)
			}
		}
		times := serverCacheTimes(t, s)
		check(t, "a file of a private repo", "/maven/"+priv+"/"+privJar, reader, "private")
		check(t, "a file of a public repo", "/maven/"+pub+"/"+pubJar, nil, times.header(true))
		check(t, "a private member's file through a public group", "/maven/"+mixed+"/"+privJar, reader, "private")
		check(t, "a public member's file through a group with a private member", "/maven/"+mixed+"/"+pubJar, nil, "private")
		check(t, "a file of a group of public members", "/maven/"+open+"/"+pubJar, nil, times.header(true))
		check(t, "a raw path under allow", "/raw/"+files+"/latest.json", nil, times.header(false))
		check(t, "a raw path under deny", "/raw/"+files+"/builds/1/app.jar", nil, times.header(true))

		// The packument is rendered per request and varies by Accept, which shared caches ignore.
		if resp, body := s.Do(t, s.NewRequest(t, http.MethodGet, "/npm/"+npmRepo+"/"+pkg, nil), nil); resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "" {
			t.Fatalf("GET the packument of a public repo: status %d, Cache-Control %q, want 200 and none: %.200s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
		}

		// A change of the settings applies to the next read.
		times = cacheTimes{fresh: 120, stale: 0, fixed: 7200}
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"cache.fresh": "2m", "cache.stale": "0s", "cache.fixed": "2h"}, s.Admin(), nil)
		check(t, "a raw path under allow after the settings change", "/raw/"+files+"/latest.json", nil, times.header(false))
		check(t, "a file of a public repo after the settings change", "/maven/"+pub+"/"+pubJar, nil, times.header(true))

		// The repo field cache replaces the times it sets, for its repo only; 0 asks every time.
		if st, b := s.API(t, http.MethodPatch, "/api/repos/"+files, map[string]any{"fields": map[string]any{"cache": map[string]any{"fresh": "soon"}}}, s.Admin()); st != http.StatusBadRequest {
			t.Fatalf("a cache time that is no duration: status %d, want 400: %s", st, b)
		}
		var repo struct {
			Fields map[string]json.RawMessage `json:"fields"`
		}
		s.MustAPI(t, http.MethodPatch, "/api/repos/"+files, map[string]any{"fields": map[string]any{"cache": map[string]any{"fresh": "0s", "fixed": "0s"}}}, s.Admin(), &repo)
		if got := string(repo.Fields["cache"]); got != `{"fresh":"0s","fixed":"0s"}` {
			t.Fatalf("the field cache after the update = %s, want the two times it sets", got)
		}
		check(t, "a raw path under allow with fresh 0 and stale 0", "/raw/"+files+"/latest.json", nil, "public, no-cache")
		check(t, "a raw path under deny with fixed 0", "/raw/"+files+"/builds/1/app.jar", nil, "public, no-cache")
		check(t, "a file of another public repo", "/maven/"+pub+"/"+pubJar, nil, times.header(true))
		s.MustAPI(t, http.MethodPatch, "/api/repos/"+files, map[string]any{"fields": map[string]any{"cache": map[string]any{"stale": "1h"}}}, s.Admin(), nil)
		check(t, "a raw path under allow with its own stale time", "/raw/"+files+"/latest.json", nil, cacheTimes{fresh: times.fresh, stale: 3600}.header(false))
		check(t, "a raw path under deny without its own fixed time", "/raw/"+files+"/builds/1/app.jar", nil, times.header(true))

		// An anonymous read through the allowed networks of a restricted repo stays private: not
		// every address reads it. The networks allow every address, so the test client reads.
		putIPRules(t, s, priv, ipRules{Read: []ipRule{{Kind: "cidr", Value: "0.0.0.0/0"}, {Kind: "cidr", Value: "::/0"}}})
		check(t, "an anonymous read of a private repo through its allowed networks", "/maven/"+priv+"/"+privJar, nil, "private")
	})
}
