//go:build e2e

package e2e

import "testing"

// TestQueryPlans runs the plan guard ("telesphorepo-server dbcheck") inside the real image. It
// checks every core and format query on a fresh database, so a query that no other test
// reaches is still checked.
func TestQueryPlans(t *testing.T) {
	t.Parallel()
	code, out := RunClient(t, ServerImage, ClientOpts{NoShell: true, Cmd: []string{"dbcheck"}})
	if code != 0 {
		t.Fatalf("telesphorepo-server dbcheck: exit %d:\n%s", code, out)
	}
	t.Logf("telesphorepo-server dbcheck:\n%s", out)
}
