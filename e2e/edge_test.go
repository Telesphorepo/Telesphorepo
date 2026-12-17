//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestEdgeWorkerDownload covers the server-side edge delivery endpoints on one S3 server: speed
// test suggestions and pass objects, edge check and reserved path, worker.zip bundle download, and
// deploy settings validation. No Cloudflare account is needed.
func TestEdgeWorkerDownload(t *testing.T) {
	t.Parallel()
	tg := StartSeaweedFS(t)
	// Its own server: it runs on S3 and changes the edge settings.
	s := StartServer(t, ServerOpts{Storage: "s3", S3: tg})
	s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"edge.home_hint": "weur"}, s.Admin(), nil)

	t.Run("speedtest", func(t *testing.T) { testEdgeSpeedTest(t, s, tg) })
	t.Run("check", func(t *testing.T) { testEdgeCheck(t, s) })
	t.Run("worker download", func(t *testing.T) {
		region := tg.Bucket + "-enam"
		updates := RandName("updates")
		s.CreateRepo(t, updates, "raw", true, nil)
		domain := updates + ".example.com"
		s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{
			"edge.home_hint": "weur", "edge.regions": []string{"enam=" + region}, "repo_domains": []string{domain + "=" + updates},
		}, s.Admin(), nil)

	var st struct {
		ServerVersion string `json:"server_version"`
		WorkerMissing string `json:"worker_missing"`
	}
	s.MustAPI(t, http.MethodGet, "/api/edge/status", nil, s.Admin(), &st)
	if st.WorkerMissing != "" {
		t.Fatalf("worker_missing = %q, want none", st.WorkerMissing)
	}

	resp, body := s.Do(t, s.NewRequest(t, http.MethodGet, "/api/edge/worker.zip", nil), s.Admin())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/edge/worker.zip = %d: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="telesphorepo-edge_`) || !strings.HasSuffix(cd, `.zip"`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("open the zip: %v", err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		files[f.Name] = b
	}
	for _, name := range []string{"dist/index.js", "package.json", "bun.lock", "README.md", "vite.config.ts", "scripts/provision.ts", "cloudflare.config.ts"} {
		if len(files["telesphorepo-edge/"+name]) == 0 {
			t.Errorf("the zip has no telesphorepo-edge/%s; it has %v", name, zipNames(files))
		}
	}
	// The provision script, Vite config and README are the files of edge/ in this tree.
	for _, name := range []string{"scripts/provision.ts", "vite.config.ts", "README.md"} {
		want, err := os.ReadFile(filepath.Join(repoRoot(t), "edge", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if got := files["telesphorepo-edge/"+name]; !bytes.Equal(got, want) {
			t.Errorf("telesphorepo-edge/%s of the zip (%d bytes) differs from edge/%s (%d bytes)", name, len(got), name, len(want))
		}
	}

	var pkg struct {
		Scripts         map[string]string `json:"scripts"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(files["telesphorepo-edge/package.json"], &pkg); err != nil {
		t.Fatalf("package.json: %v", err)
	}
	if pkg.Scripts["provision"] == "" || pkg.Scripts["deploy"] == "" || pkg.Scripts["build"] != "" {
		t.Errorf("package.json scripts = %v, want provision and deploy without build", pkg.Scripts)
	}
	for _, dep := range []string{"cf", "@cloudflare/vite-plugin", "vite"} {
		if v := pkg.DevDependencies[dep]; v == "" || strings.ContainsAny(v, "^~*") {
			t.Errorf("package.json %s = %q, want an exact version", dep, v)
		}
	}

	cfg := parseCloudflareConfig(t, files["telesphorepo-edge/cloudflare.config.ts"])
	if cfg.Entrypoint != "./dist/index.js" || cfg.Version != "" {
		t.Errorf("cloudflare.config.ts entrypoint %q, version %q; want ./dist/index.js and no version export", cfg.Entrypoint, cfg.Version)
	}
	base, err := url.Parse(s.InternalURL)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cfg.Routes, base.Host+"/maven/*") || !slices.Contains(cfg.Routes, base.Host+"/v2/*") {
		t.Errorf("routes = %v, want the maven and docker routes of %s", cfg.Routes, base.Host)
	}
	if !slices.Contains(cfg.Routes, domain+"/*") {
		t.Errorf("routes = %v, want the whole repo domain %s", cfg.Routes, domain)
	}
	if cfg.R2Buckets["HOME"] != tg.Bucket || cfg.R2Buckets["R2_ENAM"] != region {
		t.Errorf("r2_buckets = %v, want HOME %s and R2_ENAM %s", cfg.R2Buckets, tg.Bucket, region)
	}

	// The cloudflare.config.ts of a checkout has the same routes, with the sources and version export.
	resp, body = s.Do(t, s.NewRequest(t, http.MethodGet, "/api/edge/cloudflare.config.ts", nil), s.Admin())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/edge/cloudflare.config.ts = %d: %s", resp.StatusCode, body)
	}
	checkout := parseCloudflareConfig(t, body)
	if checkout.Entrypoint != "./src/index.ts" || checkout.Version != st.ServerVersion {
		t.Errorf("checkout cloudflare.config.ts entrypoint %q, version %q; want ./src/index.ts and %q", checkout.Entrypoint, checkout.Version, st.ServerVersion)
	}
	if !slices.Equal(checkout.Routes, cfg.Routes) {
		t.Errorf("checkout routes %v, zip routes %v", checkout.Routes, cfg.Routes)
	}
	})
	s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"edge.regions": []string{}, "repo_domains": []string{}}, s.Admin(), nil)
	t.Run("deploy settings", func(t *testing.T) { testEdgeDeploySettings(t, s, tg) })
}

type cfConfig struct {
	Entrypoint string
	Version    string
	Routes     []string
	R2Buckets  map[string]string
}

var (
	reCFEntrypoint = regexp.MustCompile(`entrypoint:\s*("(?:[^"\\]|\\.)*")`)
	reCFVersion    = regexp.MustCompile(`export const telesphorepoVersion = ("(?:[^"\\]|\\.)*");`)
	reCFRoute      = regexp.MustCompile(`triggers\.fetch\(\{\s*pattern:\s*("(?:[^"\\]|\\.)*")\s*\}\)`)
	reCFR2         = regexp.MustCompile(`(\w+):\s*bindings\.r2\(\{\s*name:\s*("(?:[^"\\]|\\.)*")\s*\}\)`)
)

// parseCloudflareConfig extracts the entrypoint, optional telesphorepoVersion export, fetch routes,
// and R2 bindings from a cloudflare.config.ts that the server writes.
func parseCloudflareConfig(t *testing.T, b []byte) cfConfig {
	t.Helper()
	unquote := func(raw []byte) string {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("cloudflare.config.ts string %s: %v", raw, err)
		}
		return s
	}
	cfg := cfConfig{R2Buckets: map[string]string{}}
	if m := reCFEntrypoint.FindSubmatch(b); m != nil {
		cfg.Entrypoint = unquote(m[1])
	}
	if m := reCFVersion.FindSubmatch(b); m != nil {
		cfg.Version = unquote(m[1])
	}
	for _, m := range reCFRoute.FindAllSubmatch(b, -1) {
		cfg.Routes = append(cfg.Routes, unquote(m[1]))
	}
	for _, m := range reCFR2.FindAllSubmatch(b, -1) {
		cfg.R2Buckets[string(m[1])] = unquote(m[2])
	}
	return cfg
}

func zipNames(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
