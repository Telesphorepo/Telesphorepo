//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestNexusRedirects tests post-migration Nexus 3 download URL redirects (/repository/<name>/...)
// independently of migrated Nexus sources: off by default (404 on the base URL, 421 on extra
// domains), conflict checks with own hosts and repo_domains, read-only GET/HEAD rewrites on both
// the base URL and nexus.redirect_domains across raw, Maven (with repo rename redirect), private
// repos (no UI session cookie on extra domains), npm (scoped %2f package and tarball URL base),
// and PyPI (Location header rewrite), plus 405 on writes and 404 on non-repo-rooted formats
// (Docker) and non-/repository/ paths on extra domains.
func TestNexusRedirects(t *testing.T) {
	t.Parallel()
	s := StartServer(t, ServerOpts{})

	pub, priv, mvn, npmRepo, pyRepo, img := RandName("nxpub"), RandName("nxpriv"), RandName("nxmvn"), RandName("nxnpm"), RandName("nxpy"), RandName("nximg")
	s.CreateRepo(t, pub, "raw", true, nil)
	s.CreateRepo(t, priv, "raw", false, nil)
	s.CreateRepo(t, mvn, "maven", true, nil)
	s.CreateRepo(t, npmRepo, "npm", true, nil)
	s.CreateRepo(t, pyRepo, "pypi", true, nil)
	s.CreateRepo(t, img, "docker", true, nil)

	writer, reader := RandName("w"), RandName("r")
	s.CreateUser(t, writer, "writer-pass-1234")
	s.CreateUser(t, reader, "reader-pass-1234")
	for _, r := range []string{pub, priv, mvn, npmRepo, pyRepo} {
		s.SetPerms(t, r, writer, "repo.download", "repo.publish")
	}
	s.SetPerms(t, priv, reader, "repo.download")

	put := func(path string, body []byte) {
		t.Helper()
		repo := strings.Split(path, "/")[2]
		resp, b := s.Do(t, s.NewRequest(t, http.MethodPut, path, bytes.NewReader(body)), s.PublishAuth(t, writer, repo))
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("PUT %s: status %d: %s", path, resp.StatusCode, b)
		}
	}
	latest := []byte(`{"version":"1.2.3"}`)
	jar := rawRandom(t, 2048)
	put("/raw/"+pub+"/v1/latest.json", latest)
	put("/raw/"+priv+"/v1/latest.json", latest)
	put("/maven/"+mvn+"/com/acme/lib/1.0/lib-1.0.jar", jar)

	// Publish a scoped npm package over HTTP so we test RawPath (%2f) and tarball URL rewriting
	// without starting a client container.
	scoped := "@e2e/" + RandName("lib")
	scopedEnc := "@e2e%2f" + strings.TrimPrefix(scoped, "@e2e/")
	tgz := makeMinimalNPMTarball(t, scoped, "1.0.0")
	npmPayload, _ := json.Marshal(map[string]any{
		"name":      scoped,
		"dist-tags": map[string]string{"latest": "1.0.0"},
		"versions": map[string]any{
			"1.0.0": map[string]any{"name": scoped, "version": "1.0.0"},
		},
		"_attachments": map[string]any{
			scoped + "-1.0.0.tgz": map[string]any{
				"data": base64.StdEncoding.EncodeToString(tgz),
			},
		},
	})
	npmReq := s.NewRequest(t, http.MethodPut, "/npm/"+npmRepo+"/"+scopedEnc, bytes.NewReader(npmPayload))
	npmReq.Header.Set("Content-Type", "application/json")
	if resp, b := s.Do(t, npmReq, s.PublishAuth(t, writer, npmRepo)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT scoped npm package: status %d: %s", resp.StatusCode, b)
	}

	at := func(host, method, path string, auth Auth) (*http.Response, []byte) {
		t.Helper()
		req := s.NewRequest(t, method, path, nil)
		if host != "" {
			req.Host = host
		}
		return s.Do(t, req, auth)
	}
	want := func(what string, resp *http.Response, b []byte, status int) {
		t.Helper()
		if resp.StatusCode != status {
			t.Fatalf("%s: status %d, want %d: %s", what, resp.StatusCode, status, b)
		}
	}

	nx1, nx2 := RandName("nexus1")+".example.com", RandName("nexus2")+".example.com"
	repoHost := RandName("files") + ".example.com"

	t.Run("off by default", func(t *testing.T) {
		resp, b := at("", http.MethodGet, "/repository/"+pub+"/v1/latest.json", nil)
		want("GET /repository/ while off", resp, b, http.StatusNotFound)
		if strings.Contains(strings.ToLower(string(b)), "<html") {
			t.Fatalf("GET /repository/ while off served HTML: %s", b)
		}
		// Even with redirect_domains configured, turning redirects off returns 421 on extra domains.
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"nexus.redirect_domains": []string{nx1}}, s.Admin(), nil)
		resp, b = at(nx1, http.MethodGet, "/repository/"+pub+"/v1/latest.json", nil)
		want("extra domain while redirects off", resp, b, http.StatusMisdirectedRequest)
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"nexus.redirect_domains": []string{}}, s.Admin(), nil)
	})

	t.Run("domain validation and conflicts", func(t *testing.T) {
		upload := RandName("upload") + ".example.com"
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{
			"docker.upload_url": "https://" + upload,
			"repo_domains":      []string{repoHost + "=" + pub},
		}, s.Admin(), nil)

		for _, c := range []struct {
			what string
			list []string
			says string
		}{
			{"port", []string{"nexus.example.com:8081"}, "not a domain name"},
			{"loopback", []string{"localhost"}, "not a domain name"},
			{"duplicate", []string{nx1, strings.ToUpper(nx1)}, "listed twice"},
			{"server host", []string{upload}, "an address of this server itself"},
			{"repo domain", []string{repoHost}, "repository domain"},
		} {
			st, b := s.API(t, http.MethodPatch, "/api/settings", map[string]any{"nexus.redirect_domains": c.list}, s.Admin())
			if st != http.StatusBadRequest || !strings.Contains(string(b), c.says) || !strings.Contains(string(b), "nexus.redirect_domains") {
				t.Fatalf("%s: status %d: %s, want 400 on nexus.redirect_domains saying %q", c.what, st, b, c.says)
			}
		}

		// Enable nexus.redirect_domains and verify repo_domains cannot claim a Nexus redirect domain.
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{
			"docker.upload_url":      "",
			"nexus.redirects":        true,
			"nexus.redirect_domains": []string{strings.ToUpper(nx1) + ".", nx2},
		}, s.Admin(), nil)
		st, b := s.API(t, http.MethodPatch, "/api/settings", map[string]any{
			"repo_domains": []string{repoHost + "=" + pub, nx1 + "=" + pub},
		}, s.Admin())
		if st != http.StatusBadRequest || !strings.Contains(string(b), "repo_domains") {
			t.Fatalf("repo_domains colliding with nexus.redirect_domains: status %d: %s, want 400", st, b)
		}
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"repo_domains": []string{}}, s.Admin(), nil)
	})

	t.Run("public raw and maven on base URL and extra domains", func(t *testing.T) {
		for _, host := range []string{"", nx1 + ":8080", nx2} {
			resp, b := at(host, http.MethodGet, "/repository/"+pub+"/v1/latest.json", nil)
			want("GET raw on "+host, resp, b, http.StatusOK)
			if !bytes.Equal(b, latest) {
				t.Fatalf("GET raw on %q: got %q, want %q", host, b, latest)
			}
			resp, b = at(host, http.MethodHead, "/repository/"+pub+"/v1/latest.json", nil)
			want("HEAD raw on "+host, resp, b, http.StatusOK)
			resp, b = at(host, http.MethodGet, "/repository/"+mvn+"/com/acme/lib/1.0/lib-1.0.jar", nil)
			want("GET maven on "+host, resp, b, http.StatusOK)
			if !bytes.Equal(b, jar) {
				t.Fatalf("GET maven on %q: other bytes", host)
			}
		}
	})

	t.Run("follows repo redirect after rename", func(t *testing.T) {
		renamed := RandName("nxmvn-new")
		s.MustAPI(t, http.MethodPost, "/api/repos/"+mvn+"/rename", map[string]any{"name": renamed}, s.Admin(), nil)
		for _, host := range []string{"", nx1} {
			for _, name := range []string{mvn, renamed} {
				resp, b := at(host, http.MethodGet, "/repository/"+name+"/com/acme/lib/1.0/lib-1.0.jar", nil)
				want("GET "+name+" on "+host, resp, b, http.StatusOK)
				if !bytes.Equal(b, jar) {
					t.Fatalf("GET %s on %q: other bytes", name, host)
				}
			}
		}
	})

	t.Run("private repo auth and no UI cookie on extra domain", func(t *testing.T) {
		token := s.CreateToken(t, reader, "reader-pass-1234", "nx-reader")
		sess := s.SignIn(t, reader, "reader-pass-1234")

		for _, host := range []string{"", nx1} {
			resp, b := at(host, http.MethodGet, "/repository/"+priv+"/v1/latest.json", nil)
			want("anonymous on "+host, resp, b, http.StatusUnauthorized)
			if ch := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(ch, "Basic ") {
				t.Fatalf("anonymous on %q: WWW-Authenticate %q, want Basic", host, ch)
			}
			resp, b = at(host, http.MethodGet, "/repository/"+priv+"/v1/latest.json", Basic{reader, token})
			want("token Basic on "+host, resp, b, http.StatusOK)
			if !bytes.Equal(b, latest) {
				t.Fatalf("token Basic on %q: %q", host, b)
			}
			req := s.NewRequest(t, http.MethodGet, "/repository/"+priv+"/v1/latest.json", nil)
			if host != "" {
				req.Host = host
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, b = s.Do(t, req, nil)
			want("token Bearer on "+host, resp, b, http.StatusOK)
		}

		// UI session cookie works on the base URL, but is ignored on an extra Nexus domain.
		resp, b := at("", http.MethodGet, "/repository/"+priv+"/v1/latest.json", sess)
		want("UI session on base URL", resp, b, http.StatusOK)
		resp, b = at(nx1, http.MethodGet, "/repository/"+priv+"/v1/latest.json", sess)
		want("UI session on extra domain", resp, b, http.StatusUnauthorized)
	})

	t.Run("npm scoped package and tarball URL base", func(t *testing.T) {
		for _, c := range []struct {
			host       string
			wantPrefix string
		}{
			{"", "/repository/" + npmRepo + "/"},
			{nx1, "http://" + nx1 + "/repository/" + npmRepo + "/"},
		} {
			resp, b := at(c.host, http.MethodGet, "/repository/"+npmRepo+"/"+scopedEnc, nil)
			want("GET scoped npm on "+c.host, resp, b, http.StatusOK)
			var doc npmDoc
			if err := json.Unmarshal(b, &doc); err != nil {
				t.Fatalf("decode npm packument on %q: %v: %s", c.host, err, b)
			}
			tarball := doc.Versions["1.0.0"].Dist.Tarball
			if !strings.Contains(tarball, c.wantPrefix) {
				t.Fatalf("npm tarball URL on %q = %q, want containing %q", c.host, tarball, c.wantPrefix)
			}
			u, err := url.Parse(tarball)
			if err != nil {
				t.Fatalf("parse tarball URL %q: %v", tarball, err)
			}
			resp, b = at(c.host, http.MethodGet, u.Path, nil)
			want("GET npm tarball via "+u.Path+" on "+c.host, resp, b, http.StatusOK)
			if !bytes.Equal(b, tgz) {
				t.Fatalf("npm tarball bytes mismatch on %q", c.host)
			}
		}
	})

	t.Run("pypi Location rewrite", func(t *testing.T) {
		for _, host := range []string{"", nx1} {
			resp, b := at(host, http.MethodGet, "/repository/"+pyRepo+"/simple", nil)
			want("GET pypi /simple on "+host, resp, b, http.StatusMovedPermanently)
			wantLoc := "/repository/" + pyRepo + "/simple/"
			if loc := resp.Header.Get("Location"); loc != wantLoc {
				t.Fatalf("GET pypi /simple on %q: Location %q, want %q", host, loc, wantLoc)
			}
		}
	})

	t.Run("read only", func(t *testing.T) {
		for _, host := range []string{"", nx1} {
			for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodDelete} {
				req := s.NewRequest(t, method, "/repository/"+pub+"/v1/new.txt", bytes.NewReader([]byte("nope")))
				if host != "" {
					req.Host = host
				}
				resp, b := s.Do(t, req, s.PublishAuth(t, writer, pub))
				want(method+" on "+host, resp, b, http.StatusMethodNotAllowed)
				if a := resp.Header.Get("Allow"); a != "GET, HEAD" {
					t.Fatalf("%s on %q: Allow %q, want GET, HEAD", method, host, a)
				}
			}
		}
	})

	t.Run("edge cases and extra domain boundaries", func(t *testing.T) {
		// Unclean path on extra domain redirects cleanly.
		resp, b := at(nx1, http.MethodGet, "/repository/"+pub+"/v1/../v1/latest.json", nil)
		want("unclean path on extra domain", resp, b, http.StatusMovedPermanently)
		if loc := resp.Header.Get("Location"); loc != "/repository/"+pub+"/v1/latest.json" {
			t.Fatalf("unclean path Location %q, want /repository/%s/v1/latest.json", loc, pub)
		}

		// Unknown repo, missing trailing slash, Docker repo -> 404.
		for _, p := range []string{
			"/repository/",
			"/repository/" + pub,
			"/repository/" + RandName("missing") + "/file.txt",
			"/repository/" + img + "/v2/",
		} {
			for _, host := range []string{"", nx1} {
				resp, b := at(host, http.MethodGet, p, nil)
				want("GET "+p+" on "+host, resp, b, http.StatusNotFound)
			}
		}

		// Non-/repository/ paths on extra domain return 404 (no UI or API exposure), except /healthz.
		for _, p := range []string{"/", "/index.html", "/api/me", "/raw/" + pub + "/v1/latest.json"} {
			resp, b := at(nx1, http.MethodGet, p, s.AdminBasic())
			want("GET "+p+" on extra domain", resp, b, http.StatusNotFound)
			if strings.Contains(strings.ToLower(string(b)), "<html") {
				t.Fatalf("GET %s on extra domain served HTML: %s", p, b)
			}
		}
		resp, b = at(nx1, http.MethodGet, "/healthz", nil)
		want("GET /healthz on extra domain", resp, b, http.StatusOK)
	})
}

func makeMinimalNPMTarball(t *testing.T, name, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	pj, _ := json.Marshal(map[string]string{"name": name, "version": version, "license": "MIT"})
	if err := tw.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(pj)), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(pj); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
