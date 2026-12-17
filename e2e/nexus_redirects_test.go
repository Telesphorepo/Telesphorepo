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
// independently of migrated Nexus sources: off by default (404 on the base URL), read-only GET/HEAD
// rewrites on the canonical host across raw, Maven (with repo rename redirect), private repos,
// npm (scoped %2f package and tarball URL base), and PyPI (Location header rewrite), plus 308
// forwarding from an alias_domains host, 405 on writes, and 404 on non-repo-rooted formats (Docker).
func TestNexusRedirects(t *testing.T) {
	t.Parallel()
	// Its own server: it changes nexus.redirects and alias_domains.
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

	nxAlias := RandName("nexus-old") + ".example.com"

	t.Run("off by default", func(t *testing.T) {
		resp, b := at("", http.MethodGet, "/repository/"+pub+"/v1/latest.json", nil)
		want("GET /repository/ while off", resp, b, http.StatusNotFound)
		if strings.Contains(strings.ToLower(string(b)), "<html") {
			t.Fatalf("GET /repository/ while off served HTML: %s", b)
		}
	})

	// Enable the single Nexus redirects toggle and configure an alias domain for the old Nexus host.
	s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{
		"nexus.redirects": true,
		"alias_domains":   []string{nxAlias},
	}, s.Admin(), nil)

	t.Run("old Nexus host alias 308-redirects to canonical", func(t *testing.T) {
		resp, b := at(nxAlias, http.MethodGet, "/repository/"+pub+"/v1/latest.json", nil)
		want("GET /repository/ on alias host", resp, b, http.StatusPermanentRedirect)
		// An alias redirects to base_url, which the harness sets to the server's internal URL.
		wantLoc := strings.TrimRight(s.InternalURL, "/") + "/repository/" + pub + "/v1/latest.json"
		if loc := resp.Header.Get("Location"); loc != wantLoc {
			t.Fatalf("GET /repository/ on alias host: Location %q, want %q", loc, wantLoc)
		}
	})

	t.Run("public raw and maven", func(t *testing.T) {
		resp, b := at("", http.MethodGet, "/repository/"+pub+"/v1/latest.json", nil)
		want("GET raw", resp, b, http.StatusOK)
		if !bytes.Equal(b, latest) {
			t.Fatalf("GET raw: got %q, want %q", b, latest)
		}
		resp, b = at("", http.MethodHead, "/repository/"+pub+"/v1/latest.json", nil)
		want("HEAD raw", resp, b, http.StatusOK)
		resp, b = at("", http.MethodGet, "/repository/"+mvn+"/com/acme/lib/1.0/lib-1.0.jar", nil)
		want("GET maven", resp, b, http.StatusOK)
		if !bytes.Equal(b, jar) {
			t.Fatalf("GET maven: other bytes")
		}
	})

	t.Run("follows repo redirect after rename", func(t *testing.T) {
		renamed := RandName("nxmvn-new")
		s.MustAPI(t, http.MethodPost, "/api/repos/"+mvn+"/rename", map[string]any{"name": renamed}, s.Admin(), nil)
		for _, name := range []string{mvn, renamed} {
			resp, b := at("", http.MethodGet, "/repository/"+name+"/com/acme/lib/1.0/lib-1.0.jar", nil)
			want("GET "+name, resp, b, http.StatusOK)
			if !bytes.Equal(b, jar) {
				t.Fatalf("GET %s: other bytes", name)
			}
		}
	})

	t.Run("private repo auth", func(t *testing.T) {
		token := s.CreateToken(t, reader, "reader-pass-1234", "nx-reader")
		sess := s.SignIn(t, reader, "reader-pass-1234")

		resp, b := at("", http.MethodGet, "/repository/"+priv+"/v1/latest.json", nil)
		want("anonymous", resp, b, http.StatusUnauthorized)
		if ch := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(ch, "Basic ") {
			t.Fatalf("anonymous: WWW-Authenticate %q, want Basic", ch)
		}
		resp, b = at("", http.MethodGet, "/repository/"+priv+"/v1/latest.json", Basic{reader, token})
		want("token Basic", resp, b, http.StatusOK)
		if !bytes.Equal(b, latest) {
			t.Fatalf("token Basic: %q", b)
		}
		req := s.NewRequest(t, http.MethodGet, "/repository/"+priv+"/v1/latest.json", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, b = s.Do(t, req, nil)
		want("token Bearer", resp, b, http.StatusOK)

		resp, b = at("", http.MethodGet, "/repository/"+priv+"/v1/latest.json", sess)
		want("UI session", resp, b, http.StatusOK)
	})

	t.Run("npm scoped package and tarball URL base", func(t *testing.T) {
		resp, b := at("", http.MethodGet, "/repository/"+npmRepo+"/"+scopedEnc, nil)
		want("GET scoped npm", resp, b, http.StatusOK)
		var doc npmDoc
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatalf("decode npm packument: %v: %s", err, b)
		}
		tarball := doc.Versions["1.0.0"].Dist.Tarball
		wantPrefix := "/repository/" + npmRepo + "/"
		if !strings.Contains(tarball, wantPrefix) {
			t.Fatalf("npm tarball URL = %q, want containing %q", tarball, wantPrefix)
		}
		u, err := url.Parse(tarball)
		if err != nil {
			t.Fatalf("parse tarball URL %q: %v", tarball, err)
		}
		resp, b = at("", http.MethodGet, u.Path, nil)
		want("GET npm tarball via "+u.Path, resp, b, http.StatusOK)
		if !bytes.Equal(b, tgz) {
			t.Fatalf("npm tarball bytes mismatch")
		}
	})

	t.Run("pypi Location rewrite", func(t *testing.T) {
		resp, b := at("", http.MethodGet, "/repository/"+pyRepo+"/simple", nil)
		want("GET pypi /simple", resp, b, http.StatusMovedPermanently)
		wantLoc := "/repository/" + pyRepo + "/simple/"
		if loc := resp.Header.Get("Location"); loc != wantLoc {
			t.Fatalf("GET pypi /simple: Location %q, want %q", loc, wantLoc)
		}
	})

	t.Run("read only", func(t *testing.T) {
		for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodDelete} {
			req := s.NewRequest(t, method, "/repository/"+pub+"/v1/new.txt", bytes.NewReader([]byte("nope")))
			resp, b := s.Do(t, req, s.PublishAuth(t, writer, pub))
			want(method, resp, b, http.StatusMethodNotAllowed)
			if a := resp.Header.Get("Allow"); a != "GET, HEAD" {
				t.Fatalf("%s: Allow %q, want GET, HEAD", method, a)
			}
		}
	})

	t.Run("edge cases", func(t *testing.T) {
		for _, p := range []string{
			"/repository/",
			"/repository/" + pub,
			"/repository/" + RandName("missing") + "/file.txt",
			"/repository/" + img + "/v2/",
		} {
			resp, b := at("", http.MethodGet, p, nil)
			want("GET "+p, resp, b, http.StatusNotFound)
		}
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
