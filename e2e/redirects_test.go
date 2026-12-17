//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// redirectJSON is an entry of GET /api/repos/{name}/redirects.
type redirectJSON struct {
	Name       string  `json:"name"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
}

// renameRepo renames repo from to to as the admin and checks the answer.
func renameRepo(t *testing.T, s *Server, from, to string) {
	t.Helper()
	var out struct {
		Name string `json:"name"`
	}
	s.MustAPI(t, http.MethodPost, "/api/repos/"+from+"/rename", map[string]any{"name": to}, s.Admin(), &out)
	if out.Name != to {
		t.Fatalf("rename %s to %s: the answer names %q", from, to, out.Name)
	}
}

func redirectsOf(t *testing.T, s *Server, repo string) []redirectJSON {
	t.Helper()
	var out []redirectJSON
	s.MustAPI(t, http.MethodGet, "/api/repos/"+repo+"/redirects", nil, s.Admin(), &out)
	return out
}

// TestRepoRedirects renames a Maven, an npm and a Docker repository and publishes through each
// old name, minting the publish token through the old name too: every file lands in the renamed
// repository, and Activity records the old name. A redirect's name is reserved, a repository
// takes its own old name back, and after Remove the redirect the old name answers 404 and a new
// repository can take it. A redirect added without a rename serves downloads at once, and the
// name of a repo or a redirect is refused.
func TestRepoRedirects(t *testing.T) {
	t.Parallel()
	OnLocalDisk(t, func(t *testing.T, opts ServerOpts) {
		s := ServerFor(t, opts)
		writer, pass := RandName("writer"), randHex(12)
		s.CreateUser(t, writer, pass)

		t.Run("maven", func(t *testing.T) {
			old, renamed := RandName("mvn-old"), RandName("mvn-new")
			s.CreateRepo(t, old, "maven", false, nil)
			s.SetPerms(t, old, writer, "repo.download", "repo.publish")
			renameRepo(t, s, old, renamed)

			group := "com.example.redirect" + randHex(4)
			groupPath := strings.ReplaceAll(group, ".", "/")
			jar := groupPath + "/hello/1.0.0/hello-1.0.0.jar"
			mavenPut(t, s, writer, old, jar, rawRandom(t, 2048))
			mavenPut(t, s, writer, old, groupPath+"/hello/1.0.0/hello-1.0.0.pom", []byte(mavenPOM(group, "hello", "1.0.0", "jar", "")))
			mavenPut(t, s, writer, old, groupPath+"/hello/maven-metadata.xml", []byte(fmt.Sprintf(
				"<metadata><groupId>%s</groupId><artifactId>hello</artifactId><versioning><latest>1.0.0</latest>"+
					"<release>1.0.0</release><versions><version>1.0.0</version></versions></versioning></metadata>", group)))
			if !slices.Contains(mavenAssetPaths(t, s, renamed, groupPath+"/", s.Admin()), jar) {
				t.Fatalf("the deploy through %s did not land in %s", old, renamed)
			}
			for _, name := range []string{old, renamed} {
				if resp := mavenHead(t, s, "/maven/"+name+"/"+jar, Basic{writer, pass}); resp.StatusCode != http.StatusOK {
					t.Fatalf("HEAD the jar through %s: status %d", name, resp.StatusCode)
				}
			}

			// Activity records the name that the deploy used.
			var through *auditEntry
			for _, e := range auditAll(t, s, "action=file.upload&repo="+renamed) {
				if e.Target == jar {
					through = &e
					break
				}
			}
			if through == nil || through.Repo != old || through.Detail["redirect_to"] != renamed {
				t.Fatalf("the upload event of the jar: %+v, want repo %s and redirect_to %s", through, old, renamed)
			}

			rds := redirectsOf(t, s, renamed)
			if len(rds) != 1 || rds[0].Name != old || rds[0].LastUsedAt == nil {
				t.Fatalf("redirects of %s: %+v, want %s with a last use", renamed, rds, old)
			}

			// The name of a redirect is reserved.
			st, b := s.API(t, http.MethodPost, "/api/repos", map[string]any{"name": old, "format": "raw"}, s.Admin())
			wantAPIStatus(t, "create a repository with the name of a redirect", st, b, http.StatusConflict)
			other := RandName("mvn-other")
			s.CreateRepo(t, other, "maven", false, nil)
			st, b = s.API(t, http.MethodPost, "/api/repos/"+other+"/rename", map[string]any{"name": old}, s.Admin())
			wantAPIStatus(t, "rename another repository to the name of a redirect", st, b, http.StatusConflict)
			st, b = s.API(t, http.MethodPost, "/api/repos/"+other+"/rename", map[string]any{"name": renamed}, s.Admin())
			wantAPIStatus(t, "rename to the name of a repository", st, b, http.StatusConflict)

			// Remove the redirect: the old name answers 404 and is free again.
			st, b = s.API(t, http.MethodDelete, "/api/repos/"+renamed+"/redirects/"+old, nil, s.Admin())
			wantAPIStatus(t, "remove the redirect", st, b, http.StatusNoContent)
			if resp := mavenHead(t, s, "/maven/"+old+"/"+jar, Basic{writer, pass}); resp.StatusCode != http.StatusNotFound {
				t.Fatalf("HEAD the jar through the removed redirect: status %d, want 404", resp.StatusCode)
			}
			if st, b := s.API(t, http.MethodGet, "/api/repos/"+old, nil, s.Admin()); st != http.StatusNotFound {
				t.Fatalf("GET the removed redirect: status %d, want 404: %s", st, b)
			}
			if rds := redirectsOf(t, s, renamed); len(rds) != 0 {
				t.Fatalf("redirects after the remove: %+v", rds)
			}
			s.CreateRepo(t, old, "maven", false, nil)
			if resp := mavenHead(t, s, "/maven/"+old+"/"+jar, s.AdminBasic()); resp.StatusCode != http.StatusNotFound {
				t.Fatalf("HEAD the jar in the new repository of the old name: status %d, want 404", resp.StatusCode)
			}

			// Add a redirect without a rename: the new name serves the repository at once.
			extra := RandName("mvn-extra")
			var added redirectJSON
			s.MustAPI(t, http.MethodPost, "/api/repos/"+renamed+"/redirects", map[string]any{"name": extra}, s.Admin(), &added)
			if added.Name != extra || added.CreatedAt == "" || added.LastUsedAt != nil {
				t.Fatalf("add the redirect %s: the answer is %+v", extra, added)
			}
			if resp := mavenHead(t, s, "/maven/"+extra+"/"+jar, Basic{writer, pass}); resp.StatusCode != http.StatusOK {
				t.Fatalf("HEAD the jar through the added redirect: status %d", resp.StatusCode)
			}
			if rds := redirectsOf(t, s, renamed); len(rds) != 1 || rds[0].Name != extra {
				t.Fatalf("redirects after the add: %+v, want %s", rds, extra)
			}
			if evs := auditAll(t, s, "action=repo.redirect.add&repo="+renamed); len(evs) != 1 || evs[0].Detail["redirect"] != extra {
				t.Fatalf("repo.redirect.add events of %s: %+v, want one with redirect %s", renamed, evs, extra)
			}
			st, b = s.API(t, http.MethodPost, "/api/repos/"+renamed+"/redirects", map[string]any{"name": extra}, s.Admin())
			wantAPIStatus(t, "add the same redirect again", st, b, http.StatusConflict)
			st, b = s.API(t, http.MethodPost, "/api/repos/"+other+"/redirects", map[string]any{"name": extra}, s.Admin())
			wantAPIStatus(t, "add a redirect of another repository", st, b, http.StatusConflict)
			st, b = s.API(t, http.MethodPost, "/api/repos/"+renamed+"/redirects", map[string]any{"name": old}, s.Admin())
			wantAPIStatus(t, "add a redirect with the name of a repository", st, b, http.StatusConflict)
			st, b = s.API(t, http.MethodPost, "/api/repos/"+renamed+"/redirects", map[string]any{"name": "Bad Name"}, s.Admin())
			wantAPIStatus(t, "add a redirect with a bad name", st, b, http.StatusBadRequest)
		})

		t.Run("npm", func(t *testing.T) {
			old, renamed := RandName("npm-old"), RandName("npm-new")
			s.CreateRepo(t, old, "npm", false, nil)
			s.SetPerms(t, old, writer, "repo.download", "repo.publish")
			renameRepo(t, s, old, renamed)

			pkg := RandName("lib")
			gfNPMPublish(t, s, old, pkg, "1.0.0")
			if _, d := npmGet(t, s, renamed, pkg, true, Basic{writer, pass}); d == nil || d.DistTags["latest"] != "1.0.0" {
				t.Fatalf("packument of %s in %s after the publish through %s: %+v", pkg, renamed, old, d)
			}

			// A rename back takes the old name again; the name it had becomes the redirect.
			renameRepo(t, s, renamed, old)
			if rds := redirectsOf(t, s, old); len(rds) != 1 || rds[0].Name != renamed {
				t.Fatalf("redirects after the rename back: %+v, want %s", rds, renamed)
			}
			if _, d := npmGet(t, s, renamed, pkg, true, Basic{writer, pass}); d == nil || d.DistTags["latest"] != "1.0.0" {
				t.Fatalf("packument of %s through %s after the rename back: %+v", pkg, renamed, d)
			}
		})

		t.Run("docker", func(t *testing.T) {
			old, renamed := RandName("dk-old"), RandName("dk-new")
			s.CreateRepo(t, old, "docker", false, nil)
			s.SetPerms(t, old, writer, "repo.download", "repo.publish")
			// An image from before the rename moves to the new name in the catalog.
			ociImage(t, s, Basic{writer, PublishToken(t, s, writer, old)}, old+"/before", "v1", nil, rawRandom(t, 4096))
			// A pull token from before the rename names the old name; it still pulls through both.
			st, pull, b := registryToken(t, s, Basic{writer, pass}, "repository:"+old+"/before:pull")
			wantAPIStatus(t, "pull token before the rename", st, b, http.StatusOK)
			renameRepo(t, s, old, renamed)
			for _, name := range []string{old, renamed} {
				resp, b := ociDo(t, s, http.MethodGet, "/v2/"+name+"/before/manifests/v1", nil, pull, nil)
				wantOCI(t, "pull "+name+"/before with the token of before the rename", resp, b, http.StatusOK, "")
			}

			ociImage(t, s, Basic{writer, PublishToken(t, s, writer, old)}, old+"/app", "v1", nil, rawRandom(t, 4096))
			resp, b := ociDo(t, s, http.MethodGet, "/v2/"+old+"/app/manifests/v1", nil, Basic{writer, pass}, nil)
			wantOCI(t, "pull "+old+"/app:v1 after the push through the old name", resp, b, http.StatusOK, "")
			if got := headDigest(t, s, s.AdminBasic(), renamed+"/app", "v1"); !strings.HasPrefix(got, "sha256:") {
				t.Fatalf("the push through %s: %s/app:v1 has the digest %q", old, renamed, got)
			}
			var repos []string
			catPath := "/v2/_catalog?n=1000"
			for range 50 {
				resp, b = ociDo(t, s, http.MethodGet, catPath, nil, s.AdminBasic(), nil)
				wantOCI(t, "GET "+catPath, resp, b, http.StatusOK, "")
				var cat struct {
					Repositories []string `json:"repositories"`
				}
				if err := json.Unmarshal(b, &cat); err != nil {
					t.Fatal(err)
				}
				repos = append(repos, cat.Repositories...)
				link := resp.Header.Get("Link")
				if !strings.Contains(link, `rel="next"`) {
					break
				}
				start, end := strings.IndexByte(link, '<'), strings.IndexByte(link, '>')
				if start < 0 || end <= start {
					break
				}
				catPath = link[start+1 : end]
			}
			for _, want := range []string{renamed + "/before", renamed + "/app"} {
				if !slices.Contains(repos, want) {
					t.Fatalf("catalog %v: no %s", repos, want)
				}
			}
			if slices.Contains(repos, old+"/before") {
				t.Fatalf("catalog %v still names the image under the old name", repos)
			}
		})
	})
}
