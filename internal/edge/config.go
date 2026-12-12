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
	compatibilityDate = "2026-12-12"
	copyQueueBinding  = "COPY"
)

// gapEvery is how often the Worker's gap check runs (a whole number of minutes that divides an
// hour); gapCron is its cron trigger. The status of the Edge delivery page names gapEvery, so the
// page says when the next check is due.
const gapEvery = 10 * time.Minute

var gapCron = fmt.Sprintf("*/%d * * * *", int(gapEvery/time.Minute))

// jsString encodes s as a double-quoted JavaScript/TypeScript string literal.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// copyQueue is the queue of the blob copies of the home bucket: the R2 event notification rule
// of its blobs/ sends there.
func copyQueue(homeBucket string) string { return homeBucket + "-edge-copy" }

// cloudflareConfig returns the cloudflare.config.ts of the Worker for the settings of s: the fetch
// route triggers (the base URL host with the prefix of each format that the edge serves, the
// reserved path of the check, and each repo domain whole), the bucket bindings (HOME and R2_<HINT>
// of each chosen region), the copy queue (binding COPY and its consumer trigger), the cron of the
// gap check, and the text binding PREFIX (s3.prefix). With bundled it is the config of the Worker
// folder of the download: entrypoint is "./dist/index.js", whose build already defined
// TELESPHOREPO_VERSION to the server version. Without, it is the config of a checkout of edge/:
// entrypoint is "./src/index.ts" and `export const telesphorepoVersion` tells vite.config.ts the
// server version to bake into the bundle. It fails when s cannot run edge delivery.
func (m *mod) cloudflareConfig(s *settings.Snapshot, bundled bool) ([]byte, error) {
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
	routes, domains := m.routePatterns(s, host)
	queue := copyQueue(home)

	var out bytes.Buffer
	fmt.Fprintf(&out, "// cloudflare.config.ts of the Telesphorepo edge Worker, made by the server %s for %s.\n", m.h.Version, host)
	if bundled {
		out.WriteString("// It belongs to the Worker of this download, which holds the Worker of the same server version.\n")
		out.WriteString("// In this folder, run:\n")
	} else {
		out.WriteString("// Save it in the edge folder of a checkout of the repository, then run there:\n")
	}
	out.WriteString("//   bun install\n")
	out.WriteString("//   bunx cf auth login\n")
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
	out.WriteString("\nimport { bindings, defineConfig, triggers } from \"cf/config\";\n")
	if !bundled {
		fmt.Fprintf(&out, "\nexport const telesphorepoVersion = %s;\n", jsString(m.h.Version))
	}
	entrypoint := "./src/index.ts"
	if bundled {
		entrypoint = "./dist/index.js"
	}
	out.WriteString("\nexport default defineConfig({\n")
	out.WriteString("  worker: {\n")
	fmt.Fprintf(&out, "    name: %s,\n", jsString(workerName))
	fmt.Fprintf(&out, "    entrypoint: %s,\n", jsString(entrypoint))
	fmt.Fprintf(&out, "    compatibilityDate: %s,\n", jsString(compatibilityDate))
	out.WriteString("    workersDev: false,\n")
	out.WriteString("    triggers: [\n")
	for _, r := range routes {
		fmt.Fprintf(&out, "      triggers.fetch({ pattern: %s }),\n", jsString(r))
	}
	fmt.Fprintf(&out, "      triggers.queue({ name: %s, maxBatchSize: 100, maxRetries: 10, maxBatchTimeout: 5 }),\n", jsString(queue))
	fmt.Fprintf(&out, "      triggers.scheduled({ schedule: %s }),\n", jsString(gapCron))
	out.WriteString("    ],\n")
	out.WriteString("    env: {\n")
	fmt.Fprintf(&out, "      HOME: bindings.r2({ name: %s }),\n", jsString(home))
	for _, rc := range regionsOf(s) {
		fmt.Fprintf(&out, "      %s: bindings.r2({ name: %s }),\n", binding(rc.Hint), jsString(rc.Bucket))
	}
	fmt.Fprintf(&out, "      %s: bindings.queue({ name: %s }),\n", copyQueueBinding, jsString(queue))
	fmt.Fprintf(&out, "      PREFIX: bindings.text(%s),\n", jsString(storage.S3Prefix.Get(s)))
	out.WriteString("    },\n")
	out.WriteString("    observability: {\n")
	out.WriteString("      enabled: true,\n")
	out.WriteString("      logs: { enabled: true, invocationLogs: false },\n")
	out.WriteString("    },\n")
	out.WriteString("  },\n")
	out.WriteString("});\n")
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
