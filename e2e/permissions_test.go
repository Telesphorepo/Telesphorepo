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

// Server permissions (one test per permission), the CI pipelines permission and the person
// picker (GET /api/people).

// permRoute is a route that one server permission reaches. body returns a new request body for
// each call (nil for none); ok are the answers of a holder, and problem the problem type of that
// answer ("" for any).
type permRoute struct {
	method, path string
	body         func() any
	ok           []int
	problem      string
}

// TestServerPermissions gives each server permission to its own person. The holder reaches the
// routes of the permission; every other holder gets 403 there, and the admin's password 401 with
// the refusal code session.
func TestServerPermissions(t *testing.T) {
	t.Parallel()
	// Its own server: its holders change settings and the logo.
	s := StartServer(t, ServerOpts{})
	repo := RandName("perm")
	s.CreateRepo(t, repo, "raw", false, nil)
	none := func() any { return nil }
	logo := pngOf(t, 8, 8)
	cases := []struct {
		perm     string
		routes   []permRoute
		settings bool // GET /api/settings answers 200
	}{
		{"repositories.all", []permRoute{
			{http.MethodPost, "/api/repos", func() any { return map[string]any{"name": RandName("new"), "format": "raw"} }, []int{http.StatusCreated}, ""},
			{http.MethodGet, "/api/repos/" + repo + "/grants", none, []int{http.StatusOK}, ""},
		}, false},
		{"people.manage", []permRoute{
			{http.MethodGet, "/api/users", none, []int{http.StatusOK}, ""},
			{http.MethodGet, "/api/users/" + s.AdminUser + "/access", none, []int{http.StatusOK}, ""},
			{http.MethodPost, "/api/users", func() any {
				return map[string]any{"username": RandName("new"), "password": "new-password-1", "permissions": []string{"people.manage"}}
			}, []int{http.StatusCreated}, ""},
		}, false},
		{"signin.manage", []permRoute{
			{http.MethodPatch, "/api/settings", func() any { return map[string]any{"oidc.session_ttl": "11h"} }, []int{http.StatusOK}, ""},
		}, true},
		{"storage.manage", []permRoute{
			{http.MethodGet, "/api/storage/moves/current", none, []int{http.StatusNotFound}, ""}, // no move yet
		}, true},
		{"backup.manage", []permRoute{
			{http.MethodGet, "/api/backup", none, []int{http.StatusOK}, ""},
			{http.MethodPatch, "/api/settings", func() any { return map[string]any{"backup.keep": 5} }, []int{http.StatusOK}, ""},
		}, true},
		{"network.manage", []permRoute{
			// The list route also serves repo.settings on a repo (which repositories.all holds); one list needs network.manage.
			{http.MethodGet, "/api/ip-lists/github-actions", none, []int{http.StatusOK}, ""},
			{http.MethodGet, "/api/network/proxy-candidates", none, []int{http.StatusOK}, ""},
			{http.MethodPatch, "/api/settings", func() any { return map[string]any{"trusted_proxies": []string{"192.0.2.1"}} }, []int{http.StatusOK}, ""},
		}, true},
		{"signing.manage", []permRoute{
			{http.MethodGet, "/api/signing-keys/default", none, []int{http.StatusOK}, ""},
			{http.MethodPost, "/api/signing-keys", func() any { return map[string]any{"name": RandName("key")} }, []int{http.StatusCreated}, ""},
		}, false},
		{"edge.manage", []permRoute{
			{http.MethodGet, "/api/edge/status", none, []int{http.StatusOK}, ""},
			// The server runs on the local disk, so the routes that need edge delivery answer
			// edge-not-configured.
			{http.MethodGet, "/api/edge/worker.zip", none, []int{http.StatusConflict}, "edge-not-configured"},
			{http.MethodPost, "/api/edge/check", none, []int{http.StatusConflict}, "edge-not-configured"},
			{http.MethodGet, "/api/edge/speedtest", none, []int{http.StatusOK}, ""},
			{http.MethodPost, "/api/edge/speedtest", none, []int{http.StatusConflict}, "edge-not-configured"},
			{http.MethodPost, "/api/edge/deploy", none, []int{http.StatusConflict}, "edge-deploy-refused"},
			{http.MethodPatch, "/api/settings", func() any { return map[string]any{"edge.access_ttl": "45s"} }, []int{http.StatusOK}, ""},
		}, true},
		{"nexus.manage", []permRoute{
			{http.MethodGet, "/api/nexus/sources", none, []int{http.StatusOK}, ""},
			{http.MethodPatch, "/api/settings", func() any { return map[string]any{"nexus.redirects": true} }, []int{http.StatusOK}, ""},
		}, true},
		{"settings.general", []permRoute{
			{http.MethodGet, "/api/domains", none, []int{http.StatusOK}, ""},
			{http.MethodPatch, "/api/settings", func() any { return map[string]any{"session_ttl": "100h"} }, []int{http.StatusOK}, ""},
			{http.MethodPut, "/api/identity/logo", func() any { return logo }, []int{http.StatusOK}, ""},
			{http.MethodDelete, "/api/identity/logo", none, []int{http.StatusOK}, ""},
		}, true},
		{"activity.read", []permRoute{
			{http.MethodGet, "/api/audit", none, []int{http.StatusOK}, ""},
			{http.MethodGet, "/api/audit/people", none, []int{http.StatusOK}, ""},
			{http.MethodGet, "/api/stats", none, []int{http.StatusOK}, ""},
			{http.MethodGet, "/api/publish/log", none, []int{http.StatusOK}, ""},
		}, false},
	}
	var covered []string
	for _, c := range cases {
		covered = append(covered, c.perm)
	}
	if registry := s.ServerPerms(t); !slices.Equal(slices.Sorted(slices.Values(covered)), slices.Sorted(slices.Values(registry))) {
		t.Fatalf("cases for the server permissions %v, want one case for each of %v", covered, registry)
	}

	sessions := map[string]*Session{}
	for _, c := range cases {
		u := RandName(c.perm)
		s.CreateUser(t, u, u+"-password-1", c.perm)
		sessions[c.perm] = s.SignIn(t, u, u+"-password-1")
	}

	for _, c := range cases {
		t.Run(c.perm, func(t *testing.T) {
			holder := sessions[c.perm]
			for _, r := range c.routes {
				st, b := s.API(t, r.method, r.path, r.body(), holder)
				what := fmt.Sprintf("%s %s with %s", r.method, r.path, c.perm)
				if r.problem != "" {
					wantProblem(t, what, st, b, r.ok[0], r.problem)
				} else {
					wantAPIStatus(t, what, st, b, r.ok...)
				}
				for _, o := range cases {
					if o.perm == c.perm {
						continue
					}
					st, b := s.API(t, r.method, r.path, r.body(), sessions[o.perm])
					wantAPIStatus(t, fmt.Sprintf("%s %s with %s only", r.method, r.path, o.perm), st, b, http.StatusForbidden)
				}
				// A password reaches no permission route: they need a UI session.
				st, b = s.API(t, r.method, r.path, r.body(), s.AdminBasic())
				if st != http.StatusUnauthorized || RefusalCode(b) != "session" {
					t.Fatalf("%s %s with the admin's password: status %d, want 401 with the refusal code session: %s", r.method, r.path, st, b)
				}
			}
			want := http.StatusForbidden
			if c.settings {
				want = http.StatusOK
			}
			st, b := s.API(t, http.MethodGet, "/api/settings", nil, holder)
			wantAPIStatus(t, "GET /api/settings with "+c.perm, st, b, want)
		})
	}
	if st, b := s.API(t, http.MethodGet, "/api/settings", nil, s.AdminBasic()); st != http.StatusUnauthorized || RefusalCode(b) != "session" {
		t.Fatalf("GET /api/settings with the admin's password: status %d, want 401 with the refusal code session: %s", st, b)
	}
}

// TestPipelinesPermission: a person sees and edits a CI pipeline only when they hold pipelines on
// every repository of it.
func TestPipelinesPermission(t *testing.T) {
	t.Parallel()
	s := SharedServer(t)
	mine, other, also := RandName("mine"), RandName("other"), RandName("also")
	s.CreateRepo(t, mine, "raw", false, nil)
	s.CreateRepo(t, other, "raw", false, nil)
	s.CreateRepo(t, also, "raw", false, nil)
	ci, pub := RandName("ci"), RandName("pub")
	s.CreateUser(t, ci, "ci-password-1")
	s.CreateUser(t, pub, "pub-password-1")
	s.SetPerms(t, mine, ci, "repo.download", "repo.publish", "ci.pipelines")
	s.SetPerms(t, also, ci, "repo.download", "repo.publish", "ci.pipelines") // a scope of two repositories
	s.SetPerms(t, other, ci, "repo.download", "repo.publish")
	s.SetPerms(t, mine, pub, "repo.download", "repo.publish")
	sess := s.SignIn(t, ci, "ci-password-1")

	policy := func(repos ...string) map[string]any {
		return map[string]any{
			"name": RandName("trust"), "issuer": "https://issuer.example", "audience": "telesphorepo",
			"claims": map[string][]string{"repository": {"acme/app"}}, "repos": repos,
		}
	}
	idOf := func(b []byte) int64 {
		t.Helper()
		var out struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(b, &out); err != nil || out.ID == 0 {
			t.Fatalf("trust answer %s: no id (%v)", b, err)
		}
		return out.ID
	}

	// Create: only repositories where ci holds pipelines.
	st, b := s.API(t, http.MethodPost, "/api/publish/trusts", policy(mine), sess)
	wantAPIStatus(t, "create a pipeline for a repository with pipelines", st, b, http.StatusCreated)
	own := idOf(b)
	for _, repos := range [][]string{{other}, {mine, other}, {}} {
		st, b := s.API(t, http.MethodPost, "/api/publish/trusts", policy(repos...), sess)
		wantAPIStatus(t, fmt.Sprintf("create a pipeline for %v", repos), st, b, http.StatusForbidden)
	}

	// The admin's pipelines: one in scope, one outside it.
	var inScope, outside struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	s.MustAPI(t, http.MethodPost, "/api/publish/trusts", policy(mine), s.Admin(), &inScope)
	s.MustAPI(t, http.MethodPost, "/api/publish/trusts", policy(mine, other), s.Admin(), &outside)

	var list struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	s.MustAPI(t, http.MethodGet, "/api/publish/trusts?limit=200", nil, sess, &list)
	var ids []int64
	for _, it := range list.Items {
		ids = append(ids, it.ID)
	}
	if !slices.Contains(ids, own) || !slices.Contains(ids, inScope.ID) || slices.Contains(ids, outside.ID) {
		t.Fatalf("GET /api/publish/trusts: ids %v, want %d and %d, not %d", ids, own, inScope.ID, outside.ID)
	}
	s.MustAPI(t, http.MethodGet, "/api/publish/trusts?limit=200", nil, s.Admin(), &list)
	var adminIDs []int64
	for _, it := range list.Items {
		adminIDs = append(adminIDs, it.ID)
	}
	for _, want := range []int64{own, inScope.ID, outside.ID} {
		if !slices.Contains(adminIDs, want) {
			t.Fatalf("GET /api/publish/trusts as the admin: ids %v missing %d", adminIDs, want)
		}
	}
	// ?q= keeps the names that hold it, in any case, in the caller's scope only.
	for _, c := range []struct {
		who  Auth
		q    string
		want []int64
	}{
		{sess, inScope.Name, []int64{inScope.ID}},
		{sess, strings.ToUpper(inScope.Name[3:]), []int64{inScope.ID}},
		{sess, outside.Name, nil},
		{s.Admin(), outside.Name[3:], []int64{outside.ID}},
	} {
		s.MustAPI(t, http.MethodGet, "/api/publish/trusts?q="+c.q, nil, c.who, &list)
		var got []int64
		for _, it := range list.Items {
			got = append(got, it.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Fatalf("GET /api/publish/trusts?q=%s: ids %v, want %v", c.q, got, c.want)
		}
	}

	// A pipeline outside the scope answers 404 to every route.
	out := fmt.Sprintf("/api/publish/trusts/%d", outside.ID)
	for _, m := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		var body any
		if m == http.MethodPatch {
			body = map[string]any{"disabled": true}
		}
		st, b := s.API(t, m, out, body, sess)
		wantAPIStatus(t, m+" a pipeline outside the scope", st, b, http.StatusNotFound)
	}

	// Edit in scope; a new repository outside the scope answers 403.
	mineURL := fmt.Sprintf("/api/publish/trusts/%d", own)
	s.MustAPI(t, http.MethodPatch, mineURL, map[string]any{"disabled": true}, sess, nil)
	st, b = s.API(t, http.MethodPatch, mineURL, map[string]any{"repos": []string{mine, other}}, sess)
	wantAPIStatus(t, "move a pipeline to a repository outside the scope", st, b, http.StatusForbidden)
	s.MustAPI(t, http.MethodDelete, fmt.Sprintf("/api/publish/trusts/%d", inScope.ID), nil, sess, nil)

	// Without pipelines anywhere: 403; with a password: 401.
	pubUI := s.SignIn(t, pub, "pub-password-1")
	st, b = s.API(t, http.MethodGet, "/api/publish/trusts", nil, pubUI)
	wantAPIStatus(t, "list pipelines without the permission", st, b, http.StatusForbidden)
	st, b = s.API(t, http.MethodPost, "/api/publish/trusts", policy(mine), pubUI)
	wantAPIStatus(t, "create a pipeline without the permission", st, b, http.StatusForbidden)
	st, b = s.API(t, http.MethodGet, "/api/publish/trusts", nil, Basic{ci, "ci-password-1"})
	wantAPIStatus(t, "list pipelines with a password", st, b, http.StatusUnauthorized)

	// A pipeline shows on the access page of its repository for a holder of pipelines.
	var acc repoAccess
	s.MustAPI(t, http.MethodGet, "/api/repos/"+mine+"/access", nil, sess, &acc)
	listed := false
	for _, c := range acc.Publish.CI {
		listed = listed || c.ID == own
	}
	if !listed {
		t.Fatalf("GET /api/repos/%s/access: CI %+v, want pipeline %d", mine, acc.Publish.CI, own)
	}
}

// TestPeoplePicker: GET /api/people lists the enabled usernames that hold a text, those that start
// with it first, in keyset pages, to a person with people or with access on a repository; GET
// /api/users takes the same text.
func TestPeoplePicker(t *testing.T) {
	t.Parallel()
	s := SharedServer(t)
	repo := RandName("pick")
	s.CreateRepo(t, repo, "raw", false, nil)
	base := "pick" + randHex(3)
	anna, anton, bert, gone := base+"-anna", base+"-anton", base+"-bert", base+"-anita"
	inner := "a-" + base // holds base after its start, and sorts before the names that start with it
	for _, u := range []string{anna, anton, bert, gone, inner} {
		s.CreateUser(t, u, u+"-password-1")
	}
	s.MustAPI(t, http.MethodPatch, "/api/users", map[string]any{"usernames": []string{gone}, "disabled": true}, s.Admin(), nil)
	mgr, plain := RandName("mgr"), RandName("plain")
	s.CreateUser(t, mgr, "mgr-password-1")
	s.CreateUser(t, plain, "plain-password-1")
	s.SetPerms(t, repo, mgr, "repo.download", "repo.access")
	s.SetPerms(t, repo, plain, "repo.download", "repo.publish")

	type page struct {
		Items []struct {
			Username string `json:"username"`
		} `json:"items"`
		Next *string `json:"next"`
	}
	names := func(p page) []string {
		var out []string
		for _, it := range p.Items {
			out = append(out, it.Username)
		}
		return out
	}

	for _, who := range []struct {
		what string
		sess *Session
	}{{"people.manage", s.Admin()}, {"access on a repository", s.SignIn(t, mgr, "mgr-password-1")}} {
		var p page
		s.MustAPI(t, http.MethodGet, "/api/people?q="+base+"-an", nil, who.sess, &p)
		if got := names(p); !slices.Equal(got, []string{anna, anton}) || p.Next != nil {
			t.Fatalf("GET /api/people?q=%s-an with %s: %v next %v, want [%s %s] (no disabled person)", base, who.what, got, p.Next, anna, anton)
		}
	}

	// Keyset pages: one name per page, case does not matter in q, the names that start with it
	// first.
	var all []string
	after := ""
	for range 10 {
		var p page
		path := "/api/people?limit=1&q=" + strings.ToUpper(base)
		if after != "" {
			path += "&after=" + after
		}
		s.MustAPI(t, http.MethodGet, path, nil, s.Admin(), &p)
		if len(p.Items) > 1 {
			t.Fatalf("GET %s: %d items, want at most 1", path, len(p.Items))
		}
		all = append(all, names(p)...)
		if p.Next == nil {
			break
		}
		after = *p.Next
	}
	if !slices.Equal(all, []string{anna, anton, bert, inner}) {
		t.Fatalf("pages of /api/people?q=%s: %v, want [%s %s %s %s]", base, all, anna, anton, bert, inner)
	}

	// The People list takes the same text, a disabled account included, in keyset pages.
	var users []string
	after = ""
	for range 10 {
		var p page
		path := "/api/users?limit=2&q=" + base + "-an"
		if after != "" {
			path += "&after=" + after
		}
		s.MustAPI(t, http.MethodGet, path, nil, s.Admin(), &p)
		users = append(users, names(p)...)
		if p.Next == nil {
			break
		}
		after = *p.Next
	}
	if !slices.Equal(users, []string{gone, anna, anton}) {
		t.Fatalf("pages of /api/users?q=%s-an: %v, want [%s %s %s]", base, users, gone, anna, anton)
	}
	var mid page
	s.MustAPI(t, http.MethodGet, "/api/users?q=NITA", nil, s.Admin(), &mid)
	if got := names(mid); !slices.Equal(got, []string{gone}) {
		t.Fatalf("GET /api/users?q=NITA: %v, want [%s]", got, gone)
	}

	st, b := s.API(t, http.MethodGet, "/api/people?q="+base, nil, s.SignIn(t, plain, "plain-password-1"))
	wantAPIStatus(t, "GET /api/people without people or access", st, b, http.StatusForbidden)
	st, b = s.API(t, http.MethodGet, "/api/people?q="+base, nil, s.AdminBasic())
	wantAPIStatus(t, "GET /api/people with a password", st, b, http.StatusUnauthorized)
}
