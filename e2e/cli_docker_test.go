//go:build clients

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// dindScan runs the secret scan in the Docker engine's container, with secret as $E2E_SECRET.
func dindScan(t *testing.T, d *Dind, what, secret string) {
	t.Helper()
	scanned(t, what, d.MustExec(t, what+": secret scan", "E2E_SECRET='"+secret+"'\nE2E_SCAN=''\n"+secretScan))
}

// TestCLIDocker: after setup, Docker in Docker pushes and pulls with no docker login (a device
// session); the helper answers only the hosts of the server; publish packs and pushes a Helm
// chart. TestCLIJenkins pushes from CI.
func TestCLIDocker(t *testing.T) {
	t.Parallel()
	c := newCLI(t)
	OnLocalDisk(t, func(t *testing.T, opts ServerOpts) {
		s := ServerFor(t, opts)
		host := registryHost(s)
		own := RandName("own")
		s.CreateRepo(t, own, "docker", false, nil)
		builder := RandName("builder")
		s.CreateUser(t, builder, "builder-pass-1234")
		s.SetPerms(t, own, builder, "repo.download", "repo.publish")

		t.Run("docker", func(t *testing.T) {
			t.Parallel()
			d := StartDindFile(t, c.bin, cliPath, 0o755, host)
			out := d.MustExec(t, "setup", fmt.Sprintf("set -e\nln -sf telesphorepo /usr/local/bin/docker-credential-telesphorepo\nmkdir -p /work\ncd /work\ntelesphorepo setup '%s' 2>&1\nls -A /work\n",
				s.NewSetupCode(t, builder, own).Link))
			line := `"credHelpers": {"` + host + `": "telesphorepo"}`
			wantText(t, "setup of a Docker repo", out, line)
			wantNoText(t, "setup of a Docker repo", out, "telesphorepo.toml")

			// The person adds the entry that setup printed, and Docker pushes and pulls through the
			// helper.
			img := host + "/" + own + "/app"
			d.MustExec(t, "push and pull", "set -e\nmkdir -p /root/.docker\nprintf '%s\\n' '{"+line+"}' > /root/.docker/config.json\n"+
				DockerScratchImage("/ctx", 1<<20, 3<<20)+fmt.Sprintf("docker build -q -t %[1]s:v1 /ctx\ndocker push %[1]s:v1\ndocker rmi %[1]s:v1\ndocker pull %[1]s:v1\n", img))
			found := false
			for _, it := range publishLog(t, s, own) {
				found = found || (it.Via == "device" && it.Subject == builder && it.DeviceID != nil)
			}
			if !found {
				t.Fatalf("publish log of %s: %+v, want a device session of builder", own, publishLog(t, s, own))
			}

			helperOut := d.MustExec(t, "credential helper checks", fmt.Sprintf(`set -e
echo '=== other ==='
set +e; echo other.example:5000 | docker-credential-telesphorepo get; echo "other exit: $?"; set -e
echo '=== get ==='
echo %[1]s | docker-credential-telesphorepo get
echo '=== list ==='
echo unused | docker-credential-telesphorepo list
echo '=== store ==='
set +e; echo '{}' | docker-credential-telesphorepo store; echo "store exit: $?"; set -e
echo '=== end ==='
`, host))
			wantText(t, "get for another host", section(helperOut, "other"), "credentials not found in native keychain", "other exit: 1")
			var cred struct{ ServerURL, Username, Secret string }
			getOut := strings.TrimSpace(section(helperOut, "get"))
			if json.Unmarshal([]byte(getOut), &cred) != nil || cred.ServerURL != host || cred.Username != "telesphorepo-device" || !strings.HasPrefix(cred.Secret, "trx.") {
				t.Fatalf("get: %s, want a device proof for %s", getOut, host)
			}
			var hosts map[string]string
			listOut := strings.TrimSpace(section(helperOut, "list"))
			if json.Unmarshal([]byte(listOut), &hosts) != nil || hosts[host] != "telesphorepo-device" {
				t.Fatalf("list: %s, want %s", listOut, host)
			}
			wantText(t, "store", section(helperOut, "store"), "Run: telesphorepo login <server URL>", "store exit: 1")
			dindScan(t, d, "push and pull", "")
		})

		t.Run("helm chart", func(t *testing.T) {
			t.Parallel()
			out := c.mustRun(t, helmImage, "publish a chart", `set -e
mkdir -p /work
cd /work
helm create mychart >/dev/null
cd mychart
echo '=== setup ==='
telesphorepo setup "$E2E_LINK"
cat telesphorepo.toml
echo '=== publish ==='
telesphorepo publish
`, ClientOpts{Env: map[string]string{"E2E_LINK": s.NewSetupCode(t, builder, own).Link}})
			wantText(t, "setup of a chart", section(out, "setup"), fmt.Sprintf("repo = %q", own))
			wantText(t, "publish a chart", section(out, "publish"), "helm push ", "oci://"+host+"/"+own)
			resp, b := s.Do(t, s.NewRequest(t, http.MethodGet, "/v2/"+own+"/mychart/tags/list", nil), s.AdminBasic())
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"0.1.0"`) {
				t.Fatalf("tags of the chart: status %d: %s, want 0.1.0", resp.StatusCode, b)
			}
		})

	})
}
