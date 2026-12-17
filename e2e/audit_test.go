//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The audit log: events of sign-ins, publish sessions, uploads, deletes, repos,
// permissions, users and settings; the only place that shows IP addresses.

type auditEntry struct {
	ID          int64          `json:"id"`
	Actor       string         `json:"actor"`
	ActorUserID *int64         `json:"actor_user_id"`
	Action      string         `json:"action"`
	Repo        string         `json:"repo"`
	Target      string         `json:"target"`
	Detail      map[string]any `json:"detail"`
	IP          string         `json:"ip"`
}

// auditAll lists the audit log with the query q (e.g. "action=file.upload"), following the pages.
func auditAll(t *testing.T, s *Server, q string) []auditEntry {
	t.Helper()
	var all []auditEntry
	after := ""
	for i := 0; i < 100; i++ {
		p := "/api/audit?limit=200"
		if q != "" {
			p += "&" + q
		}
		if after != "" {
			p += "&after=" + url.QueryEscape(after)
		}
		var page struct {
			Items []auditEntry `json:"items"`
			Next  *string      `json:"next"`
		}
		s.MustAPI(t, http.MethodGet, p, nil, s.Admin(), &page)
		all = append(all, page.Items...)
		if page.Next == nil {
			return all
		}
		after = *page.Next
	}
	t.Fatal("audit log: more than 100 pages")
	return nil
}

func findAudit(entries []auditEntry, action, actor string) *auditEntry {
	for i := range entries {
		if entries[i].Action == action && (actor == "" || entries[i].Actor == actor) {
			return &entries[i]
		}
	}
	return nil
}

func TestAudit(t *testing.T) {
	t.Parallel()
	// Its own server: it makes failed sign-ins, changes session_ttl and reads the whole audit log.
	s := StartServer(t, ServerOpts{})
	// Run filter checks first while no other file.upload events exist on this server.
	t.Run("filters", func(t *testing.T) { testAuditFilters(t, s) })
	repo, other := RandName("audit"), RandName("other")
	s.CreateRepo(t, repo, "maven", false, nil)
	s.CreateRepo(t, other, "raw", false, nil)
	w, pw := RandName("writer"), "writer-pass-1234"
	s.CreateUser(t, w, pw)
	s.SetPerms(t, repo, w, "repo.download", "repo.publish", "repo.delete")
	s.SetPerms(t, other, w, "repo.download", "repo.publish")

	if st, b := s.API(t, http.MethodPost, "/api/auth/login", map[string]string{"username": w, "password": "wrong-password"}, nil); st != http.StatusUnauthorized {
		t.Fatalf("login with a wrong password: status %d: %s", st, b)
	}
	// A password typed into the name field is no account's name: the log keeps no trace of it.
	if st, b := s.API(t, http.MethodPost, "/api/auth/login", map[string]string{"username": "pasted-Secret-77", "password": "x"}, nil); st != http.StatusUnauthorized {
		t.Fatalf("login with an unknown name: status %d: %s", st, b)
	}
	sess := s.Login(t, w, pw)
	ps := s.MintSession(t, w, repo)
	resp, body := authPut(t, s, "/maven/"+repo+"/g/a/1.0/a-1.0.jar", "jar", ps.Auth())
	wantStatus(t, resp, body, http.StatusCreated)
	resp, body = rawPut(t, s, "/raw/"+other+"/f.bin", []byte("x"), s.MintSession(t, w, other).Auth())
	wantStatus(t, resp, body, http.StatusCreated)
	mustDelete(t, s, repo, "path", "g/a/1.0/a-1.0.jar", ps.Auth(), 1)
	if st := s.CloseSession(t, ps); st/100 != 2 {
		t.Fatalf("close session: status %d", st)
	}
	setSetting(t, s, "session_ttl", "100h")
	s.MustAPI(t, http.MethodPatch, "/api/users/"+w, map[string]any{"password": "new-writer-pass-99"}, s.Admin(), nil)
	s.MustAPI(t, http.MethodPatch, "/api/repos/"+repo, map[string]any{"description": "audited repo"}, s.Admin(), nil)

	all := auditAll(t, s, "")
	for _, c := range []struct{ action, actor string }{
		{"signin.failed", w}, {"signin.success", w}, {"publish.session.create", w}, {"file.upload", w}, {"file.delete", w},
		{"publish.session.close", w}, {"settings.update", s.AdminUser}, {"user.create", s.AdminUser},
		{"user.update", s.AdminUser}, {"repo.create", s.AdminUser}, {"repo.update", s.AdminUser},
		{"grant.set", s.AdminUser},
	} {
		if findAudit(all, c.action, c.actor) == nil {
			t.Fatalf("audit log has no %s event by %s", c.action, c.actor)
		}
	}
	for i := 1; i < len(all); i++ {
		if all[i].ID >= all[i-1].ID {
			t.Fatalf("audit log is not newest first at %d: %d after %d", i, all[i].ID, all[i-1].ID)
		}
	}

	failed := findAudit(all, "signin.failed", w)
	if failed.IP == "" {
		t.Fatalf("failed sign-in without an IP address: %+v", failed)
	}
	ip := failed.IP
	var up *auditEntry
	for i := range all {
		if all[i].Action == "file.upload" && all[i].Repo == repo {
			up = &all[i]
		}
	}
	if up == nil || up.Actor != w || up.Target != "g/a/1.0/a-1.0.jar" || up.ActorUserID == nil {
		t.Fatalf("upload event %+v: want actor %s, target g/a/1.0/a-1.0.jar and the user id", up, w)
	}
	if del := findAudit(all, "file.delete", w); del.Detail["count"] != float64(1) {
		t.Fatalf("delete event %+v: want count 1", del)
	}
	// Settings and user changes name the keys and fields, never the values.
	raw, _ := json.Marshal(all)
	for _, secret := range []string{"100h", "new-writer-pass-99", "wrong-password", "pasted-Secret-77", ps.Token} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("audit log holds the value %q", secret)
		}
	}
	if set := findAudit(all, "settings.update", s.AdminUser); fmt.Sprint(set.Detail["keys"]) != "[session_ttl]" {
		t.Fatalf("settings event %+v: want keys [session_ttl]", set)
	}

	// w holds delete, so w signs in with the second factor.
	user := Basic{w, "new-writer-pass-99"}
	sess = s.SignIn(t, w, "new-writer-pass-99")

	// No other API shows an IP address.
	for _, c := range []struct {
		path string
		auth Auth
	}{
		{"/api/me", sess}, {"/api/devices", sess}, {"/api/publish/sessions", sess}, {"/api/tokens", user},
		{"/api/repos", user}, {"/api/repos/" + repo, user}, {"/api/repos/" + repo + "/tree", user},
		{"/api/repos/" + repo + "/assets", user}, {"/api/publish/log", s.Admin()}, {"/api/devices", s.Admin()},
		{"/api/users", s.Admin()},
	} {
		st, b := s.API(t, http.MethodGet, c.path, nil, c.auth)
		if st != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", c.path, st, b)
		}
		if strings.Contains(string(b), ip) || strings.Contains(string(b), `"ip"`) {
			t.Fatalf("GET %s shows an IP address: %s", c.path, b)
		}
	}
}
