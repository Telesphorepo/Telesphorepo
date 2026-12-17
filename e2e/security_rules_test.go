//go:build e2e

package e2e

import (
	"net/http"
	"testing"
)

// A permission over one repo, or one settings group, never reaches past it: what a change would
// give or expose beyond the repo needs the permission of that, a password alone never replaces a
// second factor, a session alone never changes the password, and a publish token has an end.
func TestPermissionsStayInTheirBounds(t *testing.T) {
	t.Parallel()
	// Its own server: it changes publish.session_max_age and enrolls with the device flow.
	s := StartServer(t, ServerOpts{})
	pub, priv, grp, prx, deb := RandName("pub"), RandName("priv"), RandName("grp"), RandName("prx"), RandName("deb")
	s.CreateRepo(t, pub, "maven", true, nil)
	s.CreateRepo(t, priv, "maven", false, nil)
	s.CreateGroup(t, grp, "maven", false, []string{pub})
	s.CreateProxy(t, prx, "maven", false, map[string]any{"remote_url": "https://repo.example.invalid/maven2/", "username": "u", "password": "remote-secret"}, true)
	s.CreateRepo(t, deb, "debian", true, nil)
	key := RandName("key")
	s.MustAPI(t, http.MethodPost, "/api/signing-keys", map[string]any{"name": key}, s.Admin(), nil)

	// m manages the settings of the group, the proxy and the Debian repo, and nothing else.
	m := RandName("manager")
	s.CreateUser(t, m, "manager-pass-1")
	for _, r := range []string{grp, prx, deb} {
		s.SetPerms(t, r, m, "repo.download", "repo.settings")
	}
	sess := s.SignIn(t, m, "manager-pass-1")

	want := func(what string, st int, b []byte, code int) {
		t.Helper()
		if st != code {
			t.Fatalf("%s: status %d, want %d: %s", what, st, code, b)
		}
	}

	// A group's member serves its files to the group's readers: adding one needs its settings.
	st, b := s.API(t, http.MethodPut, "/api/repos/"+grp+"/members", map[string]any{"members": []string{pub, priv}}, sess)
	want("adding a private repo m does not manage to the group", st, b, http.StatusForbidden)
	st, b = s.API(t, http.MethodPut, "/api/repos/"+grp+"/members", map[string]any{"members": []string{pub}}, sess)
	want("keeping the members as they are", st, b, http.StatusOK)

	// The address of a proxy's remote is the server's to choose, and the stored password goes
	// only to the address it was given for.
	moved := map[string]any{"proxy": map[string]any{"remote_url": "https://attacker.example.invalid/"}}
	st, b = s.API(t, http.MethodPatch, "/api/repos/"+prx, moved, sess)
	want("m moving the proxy's remote", st, b, http.StatusForbidden)
	st, b = s.API(t, http.MethodPatch, "/api/repos/"+prx, moved, s.Admin())
	want("moving the remote without its password", st, b, http.StatusBadRequest)

	// A signing key signs for every repo that names it: choosing one is managing the keys.
	st, b = s.API(t, http.MethodPatch, "/api/repos/"+deb, map[string]any{"fields": map[string]any{"signing_key": key}}, sess)
	want("m choosing another signing key", st, b, http.StatusForbidden)

	// The SSO permission map gives server permissions: only someone who holds them saves it.
	sso := RandName("sso")
	s.CreateUser(t, sso, "sso-admin-pass-1", "signin.manage")
	st, b = s.API(t, http.MethodPatch, "/api/settings", map[string]any{
		"oidc.permission_claim": "groups", "oidc.permission_map": map[string][]string{"admins": {"people.manage"}},
	}, s.SignIn(t, sso, "sso-admin-pass-1"))
	want("a signin.manage holder mapping a claim to People", st, b, http.StatusForbidden)

	// m has second factors now (SignIn enrolled them, each after the first with a proof): a
	// new one needs a proof of one of them.
	st, b = s.API(t, http.MethodPost, "/api/security/totp/begin", map[string]string{"name": "another"}, sess)
	want("adding a factor without a proof of one", st, b, http.StatusBadRequest)

	// A publish session renewed for ever still ends publish.session_max_age after it started.
	s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{"publish.session_max_age": "1m"}, s.Admin(), nil)
	s.SetPerms(t, pub, m, "repo.download", "repo.publish")
	d := s.EnrollDevice(t, m)
	nonce := s.Challenge(t, d.ID)
	ps := mustSession(t, "mint a renewable session")(s.API(t, http.MethodPost, "/api/publish/sessions?renewable=1",
		map[string]any{"device_id": d.ID, "repo": pub, "nonce": nonce, "signature": d.Sign(nonce, pub)}, nil))
	var renewed struct {
		ValidForMS int64 `json:"valid_for_ms"`
	}
	s.MustAPI(t, http.MethodPost, "/api/publish/sessions/"+ps.ID+"/renew", map[string]string{"renewal_key": ps.RenewalKey}, ps.Auth(), &renewed)
	if renewed.ValidForMS <= 0 || renewed.ValidForMS > 60_000 {
		t.Fatalf("a renewal under a 1m limit: valid for %d ms, want at most 60000", renewed.ValidForMS)
	}

	// A new password of one's own needs the current one.
	st, b = s.API(t, http.MethodPatch, "/api/users/"+m, map[string]any{"password": "manager-pass-2"}, sess)
	want("a new password without the current one", st, b, http.StatusForbidden)
}
