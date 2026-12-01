package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Telesphorepo/Telesphorepo/internal/settings"
	"github.com/Telesphorepo/Telesphorepo/internal/storage"
)

// The fixed parts of the Worker configuration.
const (
	workerName        = "telesphorepo-edge"
	compatibilityDate = "2026-10-01"
	copyQueueBinding  = "COPY"
)

// gapEvery is how often the Worker's gap check runs (a whole number of minutes that divides an
// hour); gapCron is its cron trigger. The status of the Edge delivery page names gapEvery, so the
// page says when the next check is due.
const gapEvery = 10 * time.Minute

var gapCron = fmt.Sprintf("*/%d * * * *", int(gapEvery/time.Minute))

// versionDefine is the global of the Worker that a build defines to the server version
// (wrangler define): the build that the Worker reports.
const versionDefine = "TELESPHOREPO_VERSION"

// versionLiteral is the define value of version: a JavaScript string literal.
func versionLiteral(version string) string {
	b, _ := json.Marshal(version)
	return string(b)
}

// copyQueue is the queue of the blob copies of the home bucket: the R2 event notification rule
// of its blobs/ sends there.
func copyQueue(homeBucket string) string { return homeBucket + "-edge-copy" }

// wrangler returns the wrangler.jsonc of the Worker for the settings of s: the routes (the base
// URL host with the prefix of each format that the edge serves, the reserved path of the
// check, and each repo domain whole), the bucket bindings (HOME and
// R2_<HINT> of each chosen region), the copy queue (binding COPY), the cron of the gap check and
// the var PREFIX (s3.prefix). With bundled it is the config of the Worker folder of the download:
// "main" is the bundle dist/index.js with "no_bundle", which the build defined to the server
// version. Without, it is the config of a checkout of edge/: "main" is src/index.ts and the
// define of TELESPHOREPO_VERSION to the server version goes into the bundle that deploy builds.
// It fails when s cannot run edge delivery.
func (m *mod) wrangler(s *settings.Snapshot, bundled bool) ([]byte, error) {
	if storage.Backend.Get(s) != "s3" {
		return nil, errors.New("edge delivery needs storage s3 (Cloudflare R2)")
	}
	host, err := baseHost(s)
	if err != nil {
		return nil, err
	}
	if HomeHint.Get(s) == "" {
		return nil, errors.New("choose the location of the home bucket (edge.home_hint) first")
	}
	home := storage.S3Bucket.Get(s)
	type r2 struct {
		Binding    string `json:"binding"`
		BucketName string `json:"bucket_name"`
	}
	type producer struct {
		Binding string `json:"binding"`
		Queue   string `json:"queue"`
	}
	type consumer struct {
		Queue           string `json:"queue"`
		MaxBatchSize    int    `json:"max_batch_size"`
		MaxRetries      int    `json:"max_retries"`
		MaxBatchTimeout int    `json:"max_batch_timeout"`
	}
	routes, domains := m.routePatterns(s, host)
	buckets := []r2{{Binding: "HOME", BucketName: home}}
	for _, rc := range regionsOf(s) {
		buckets = append(buckets, r2{Binding: binding(rc.Hint), BucketName: rc.Bucket})
	}
	cfg := map[string]any{
		"$schema":            "node_modules/wrangler/config-schema.json",
		"name":               workerName,
		"main":               "src/index.ts",
		"compatibility_date": compatibilityDate,
		"workers_dev":        false,
		"routes":             routes,
		"r2_buckets":         buckets,
		"queues": map[string]any{
			"producers": []producer{{Binding: copyQueueBinding, Queue: copyQueue(home)}},
			"consumers": []consumer{{Queue: copyQueue(home), MaxBatchSize: 100, MaxRetries: 10, MaxBatchTimeout: 5}},
		},
		"triggers":      map[string]any{"crons": []string{gapCron}},
		"vars":          map[string]string{"PREFIX": storage.S3Prefix.Get(s)},
		"observability": observability,
	}
	if bundled {
		cfg["main"] = "dist/index.js"
		cfg["no_bundle"] = true
	} else {
		// The Worker's VERSION: the build that it reports.
		cfg["define"] = map[string]string{versionDefine: versionLiteral(m.h.Version)}
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cfg); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "// wrangler.jsonc of the Telesphorepo edge Worker, made by the server %s for %s.\n", m.h.Version, host)
	if bundled {
		out.WriteString("// It belongs to the Worker of this download, which holds the Worker of the same server version.\n")
		out.WriteString("// In this folder, run:\n")
	} else {
		out.WriteString("// Save it in the edge folder of a checkout of the repository, then run there:\n")
	}
	out.WriteString("//   bun install\n")
	out.WriteString("//   bunx wrangler login\n")
	out.WriteString("//   bun run provision\n")
	out.WriteString("//   bun run deploy\n")
	out.WriteString("// In CI, set CLOUDFLARE_API_TOKEN (Workers Admin, Workers R2 Storage Edit, Queues Edit, and\n")
	out.WriteString("// Workers Routes Edit and Zone Read on the zones of the routes) in\n")
	out.WriteString("// place of the login. Run provision and deploy again after a region change, and deploy the\n")
	if bundled {
		out.WriteString("// Worker of each server release: download it again from Settings > Edge delivery.\n")
	} else {
		out.WriteString("// Worker of each server release.\n")
	}
	if len(domains) > 0 {
		out.WriteString("// A route must be on a zone of the Cloudflare account of the Worker: a repository domain whose\n")
		out.WriteString("// zone is in another account gets no edge. Take its route out here, and the server serves it.\n")
	}
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

// routePatterns returns the route patterns of the Worker for the settings s and the base URL host: the
// prefix of each format that the edge serves, the reserved path of the check, and each repo
// domain whole; and the repo domains, sorted.
func (m *mod) routePatterns(s *settings.Snapshot, host string) ([]string, []string) {
	routes := []string{}
	seen := map[string]bool{}
	for _, f := range m.h.Formats.All() {
		if f.Edge == nil {
			continue
		}
		p := host + f.Edge.Prefix(f.Name) + "*"
		if !seen[p] {
			seen[p] = true
			routes = append(routes, p)
		}
	}
	// The reserved path of the check of the Worker (POST /api/edge/check).
	routes = append(routes, host+checkPrefix+"*")
	// Each repo domain, whole: every path of it is a file of its repo.
	domains := slices.Sorted(maps.Keys(m.h.RepoDomains(s)))
	for _, d := range domains {
		routes = append(routes, d+"/*")
	}
	return routes, domains
}

// observability turns on Workers Logs (the console output of the fetch, the cron and the queue in
// the Cloudflare dashboard) without its invocation logs: those keep each request with its URL,
// and the query string of a signed download link holds its signature.
var observability = map[string]any{"enabled": true, "logs": map[string]any{"enabled": true, "invocation_logs": false}}
