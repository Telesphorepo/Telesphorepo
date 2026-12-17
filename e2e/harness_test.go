//go:build e2e || import || clients

package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	_ "modernc.org/sqlite"

	"github.com/Telesphorepo/Telesphorepo/internal/e2erun"
)

// Shared named volumes for build-tool and download caches.
const (
	M2Volume         = "telesphorepo-e2e-m2"
	GradleVolume     = "telesphorepo-e2e-gradle"
	PipVolume        = "telesphorepo-e2e-pip"
	PowerShellVolume = "telesphorepo-e2e-pwsh"
)

// ---------------------------------------------------------------- server

type ServerOpts struct {
	Alias      string            // network alias; default "repo-<random>"
	Env        map[string]string // overrides/extra TR_* vars (applied last)
	Storage    string            // "fs" (default) | "s3"
	S3         *S3Target         // required when Storage == "s3"
	Files      []ContainerFile   // extra files copied into the server container
	DataVolume string            // named volume mounted at /data; default: the container's own
	Mounts     map[string]string // more named volumes: volume -> container path
	// NoBootstrapAdmin omits TR_BOOTSTRAP_ADMIN_*: the server creates "admin" with a random
	// password and prints it in its startup banner; StartServer reads it from the logs.
	NoBootstrapAdmin bool
	// Aliases are extra network aliases of the server on TestNetwork.
	Aliases []string
	// TLS makes the harness reach the server over HTTPS (the server needs TR_TLS_CERT_FILE and
	// TR_TLS_KEY_FILE in Env and the files in Files); it accepts any certificate.
	TLS bool
}

// isDefault reports whether opts are the defaults: the fs store, and no alias, env, files,
// volumes, TLS or random admin password of the test's own.
func (opts ServerOpts) isDefault() bool {
	return opts.Alias == "" && len(opts.Env) == 0 && (opts.Storage == "" || opts.Storage == "fs") && opts.S3 == nil &&
		len(opts.Files) == 0 && opts.DataVolume == "" && len(opts.Mounts) == 0 && !opts.NoBootstrapAdmin &&
		len(opts.Aliases) == 0 && !opts.TLS
}

// isDefaultS3 reports whether opts ask for the default S3 store (SeaweedFS) and nothing else.
func (opts ServerOpts) isDefaultS3() bool {
	return opts.Storage == "s3" && opts.S3 == nil && opts.Alias == "" && len(opts.Env) == 0 &&
		len(opts.Files) == 0 && opts.DataVolume == "" && len(opts.Mounts) == 0 && !opts.NoBootstrapAdmin &&
		len(opts.Aliases) == 0 && !opts.TLS
}

type Server struct {
	testcontainers.Container
	URL         string // host-mapped base URL, e.g. http://localhost:PORT
	InternalURL string // http://<alias>:8080, reachable from containers on TestNetwork
	Alias       string
	AdminUser   string
	AdminPass   string
	S3          *S3Target // non-nil when Storage == "s3"

	shared    bool // a shared server (SharedServer): sharedGuard checks what its tests do
	mu        sync.Mutex
	users     map[string]*harnessUser // what the harness knows about each user (see publish helpers)
	adminSess *Session                // see Admin
}

// StartServer starts a server container of the test's own on TestNetwork and waits for /healthz.
// A test that may share a server takes SharedServer (or ServerFor) instead.
func StartServer(t testing.TB, opts ServerOpts) *Server {
	t.Helper()
	if opts.Storage == "s3" && opts.S3 == nil {
		opts.S3 = StartSeaweedFS(t)
	}
	srv, c, err := startServer(opts)
	registerCleanup(t, c, "server "+srv.Alias)
	if err != nil {
		t.Fatalf("start server: %v", err)
	}
	if opts.NoBootstrapAdmin {
		srv.AdminPass = srv.BannerPassword(t)
	}
	return srv
}

// startServer starts a server container on TestNetwork and waits for /healthz. It returns the
// container also when the start failed after the container was created, so the caller removes it.
// The admin password of a server with NoBootstrapAdmin is the caller's to read (BannerPassword).
func startServer(opts ServerOpts) (*Server, *testcontainers.DockerContainer, error) {
	ctx := context.Background()
	if opts.Alias == "" {
		opts.Alias = RandName("repo")
	}
	adminPass := randHex(16)
	scheme := "http"
	if opts.TLS {
		scheme = "https"
	}
	srv := &Server{InternalURL: scheme + "://" + opts.Alias + ":8080", Alias: opts.Alias, AdminUser: "admin", AdminPass: adminPass, S3: opts.S3}
	env := map[string]string{
		"TR_COOKIE_SECURE":   "false",
		"TR_INDEX_DEBOUNCE":  "300ms",
		"TR_INDEX_MAX_DELAY": "3s",
		"TR_LOG_LEVEL":       "debug",
		"TR_BASE_URL":        srv.InternalURL,
	}
	if !opts.NoBootstrapAdmin {
		env["TR_BOOTSTRAP_ADMIN_USER"] = "admin"
		env["TR_BOOTSTRAP_ADMIN_PASSWORD"] = adminPass
	}
	var files []testcontainers.ContainerFile
	switch opts.Storage {
	case "", "fs":
	case "s3":
		if opts.S3 == nil {
			return srv, nil, errors.New("storage s3 requires an S3 target")
		}
		for k, v := range opts.S3.ServerEnv() {
			env[k] = v
		}
	default:
		return srv, nil, fmt.Errorf("unknown storage %q", opts.Storage)
	}
	for k, v := range opts.Env {
		env[k] = v
	}
	for _, f := range opts.Files {
		files = append(files, f.tc())
	}
	var mounts []testcontainers.ContainerMount
	if opts.DataVolume != "" {
		mounts = append(mounts, testcontainers.VolumeMount(opts.DataVolume, "/data"))
	}
	for vol, target := range opts.Mounts {
		mounts = append(mounts, testcontainers.VolumeMount(vol, testcontainers.ContainerMountTarget(target)))
	}

	c, err := runContainer(ctx, ServerImage,
		e2eContainer,
		testcontainers.WithEnv(env),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithFiles(files...),
		testcontainers.WithMounts(mounts...),
		network.WithNetwork(append([]string{opts.Alias}, opts.Aliases...), TestNetwork),
		testcontainers.WithWaitStrategyAndDeadline(90*time.Second, wait.ForHTTP("/healthz").WithPort("8080/tcp").WithTLS(opts.TLS).WithAllowInsecure(opts.TLS).
			WithPollInterval(50*time.Millisecond).WithStartupTimeout(90*time.Second)),
	)
	if err != nil {
		return srv, c, err
	}
	srv.Container = c
	if srv.URL, err = c.PortEndpoint(ctx, "8080/tcp", scheme); err != nil {
		return srv, c, fmt.Errorf("server endpoint: %w", err)
	}
	return srv, c, nil
}

// ---------------------------------------------------------------- shared servers

// Tests that need nothing of a server but what any server has share the servers of the run
// (SharedServer). Each test on one makes its own repos, users and other named things with
// RandName, and leaves alone what every test of the server relies on: AGENTS.md and SPEC.md
// ("Testing") say what that is. sharedGuard fails a test that changes it anyway.

// testsPerSharedServer is how many tests share one server at a time. Every test of a shared
// server reaches it from the one address of the host, and the failed sign-in limit of an address
// (internal/auth/ratelimit.go: 10 attempts) counts the password checks in flight: the eleventh
// check at once from one address is refused. A test checks one password at a time.
const testsPerSharedServer = 8

// sharedSlot is one server of a pool, started by the first test it is handed to.
type sharedSlot struct {
	start sync.Mutex // held while the server starts; a failed start is tried again by the next test
	srv   *Server
	tests int // the tests that hold the server now (guarded by pool.mu)
}

type sharedServerPool struct {
	mu       sync.Mutex
	slots    []*sharedSlot
	maxSlots int
	makeOpts func(t testing.TB) ServerOpts
}

func (p *sharedServerPool) acquire(t testing.TB) *Server {
	t.Helper()
	p.mu.Lock()
	if p.slots == nil {
		parallel := runtime.GOMAXPROCS(0)
		if f := flag.Lookup("test.parallel"); f != nil {
			if n, err := strconv.Atoi(f.Value.String()); err == nil && n > 0 {
				parallel = n
			}
		}
		n := (parallel + testsPerSharedServer - 1) / testsPerSharedServer
		if p.maxSlots > 0 && n > p.maxSlots {
			n = p.maxSlots
		}
		for range max(n, 1) {
			p.slots = append(p.slots, &sharedSlot{})
		}
	}
	slot := p.slots[0]
	for _, s := range p.slots[1:] {
		if s.tests < slot.tests {
			slot = s
		}
	}
	slot.tests++
	p.mu.Unlock()
	t.Cleanup(func() {
		p.mu.Lock()
		slot.tests--
		p.mu.Unlock()
	})

	slot.start.Lock()
	if slot.srv == nil {
		srv, c, err := startServer(p.makeOpts(t))
		if err != nil {
			slot.start.Unlock()
			if c != nil {
				err = fmt.Errorf("%w\n%s", err, containerLogs(c))
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				_ = c.Terminate(ctx, testcontainers.StopTimeout(0))
				cancel()
			}
			t.Fatalf("start a shared server: %v", err)
		}
		srv.shared = true
		slot.srv = srv
	}
	srv := slot.srv
	slot.start.Unlock()

	began := time.Now()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("---- the last lines of the log of the shared server %s since the test began (other tests' lines are among them) ----\n%s",
				srv.Alias, srv.logSince(began, 300))
		}
	})
	return srv
}

func (p *sharedServerPool) stopAll(wg *sync.WaitGroup) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, slot := range p.slots {
		if slot.srv != nil {
			srv := slot.srv
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				_ = srv.Container.Terminate(ctx, testcontainers.StopTimeout(0))
				cancel()
			})
		}
	}
}

var (
	sharedPool = &sharedServerPool{
		maxSlots: 3,
		// A .test alias lets passkey tests (which need a domain with a dot) share the pool too.
		makeOpts: func(testing.TB) ServerOpts { return ServerOpts{Alias: RandName("shared") + ".test"} },
	}
	sharedS3Pool = &sharedServerPool{
		maxSlots: 2,
		makeOpts: func(t testing.TB) ServerOpts {
			return ServerOpts{Alias: RandName("shared-s3"), Storage: "s3", S3: StartSeaweedFS(t)}
		},
	}
	sharedRemotePool = &sharedServerPool{
		maxSlots: 1,
		makeOpts: func(testing.TB) ServerOpts { return ServerOpts{Alias: RandName("remote")} },
	}
)

// SharedServer returns a server that the test shares with other tests of the run: one of a pool
// of servers with the default fs options, the one that the fewest tests hold. It lives until the
// run ends (stopSharedServers). When the test fails, the log of the server since the test began is
// in its output.
func SharedServer(t testing.TB) *Server {
	t.Helper()
	return sharedPool.acquire(t)
}

// SharedS3Server returns a shared server backed by the run-wide SeaweedFS S3 gateway.
func SharedS3Server(t testing.TB) *Server {
	t.Helper()
	return sharedS3Pool.acquire(t)
}

// SharedRemoteServer returns a shared server distinct from SharedServer, for proxy and group tests
// that need an unmodified second server as an upstream.
func SharedRemoteServer(t testing.TB) *Server {
	t.Helper()
	return sharedRemotePool.acquire(t)
}

// ServerFor returns a server with opts: a shared server for the default fs or S3 options, else a
// server of the test's own. A test that may share a server calls it in ForEachStorage and
// OnLocalDisk.
func ServerFor(t testing.TB, opts ServerOpts) *Server {
	t.Helper()
	switch {
	case opts.isDefault():
		return SharedServer(t)
	case opts.isDefaultS3():
		return SharedS3Server(t)
	default:
		return StartServer(t, opts)
	}
}

// stopSharedServers removes every shared server at the end of the run.
func stopSharedServers() {
	var wg sync.WaitGroup
	sharedPool.stopAll(&wg)
	sharedS3Pool.stopAll(&wg)
	sharedRemotePool.stopAll(&wg)
	wg.Wait()
}

// logSince returns at most the last n lines that the server wrote since the time since, through
// the API of the container engine, which reads only those: the log of a shared server holds the
// lines of every test of the run.
func (s *Server) logSince(since time.Time, n int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dc, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return "(logs unavailable: " + err.Error() + ")"
	}
	defer dc.Close()
	rc, err := dc.ContainerLogs(ctx, s.GetContainerID(), client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Since: strconv.FormatInt(since.Unix(), 10), Tail: strconv.Itoa(n),
	})
	if err != nil {
		return "(logs unavailable: " + err.Error() + ")"
	}
	defer rc.Close()
	var b bytes.Buffer
	if _, err := stdcopy.StdCopy(&b, &b, rc); err != nil {
		b.WriteString("(logs cut short: " + err.Error() + ")")
	}
	return b.String()
}

// sharedGuard fails a test of a shared server that changed what every test of the server relies
// on: a server-wide setting or resource, or the session of the bootstrap admin. It runs after
// each request of the harness with the answer's status; a refused change changed nothing.
func (s *Server) sharedGuard(t testing.TB, req *http.Request, status int, auth Auth) {
	t.Helper()
	if !s.shared || status/100 != 2 || req.Method == http.MethodGet || req.Method == http.MethodHead {
		return
	}
	p := req.URL.Path
	what := ""
	switch {
	case p == "/api/settings" || p == "/api/network/trusted-proxies" || p == "/api/identity/logo" || p == "/api/backup/run":
		what = "a server-wide setting"
	case strings.HasPrefix(p, "/api/storage/") || strings.HasPrefix(p, "/api/edge/") || strings.HasPrefix(p, "/api/nexus/"):
		what = "the store, the edge or a Nexus source of the server"
	case p == "/api/users/"+s.AdminUser || p == "/api/users/"+s.AdminUser+"/permissions":
		what = "the bootstrap admin"
	case p == "/api/auth/logout" && sessionOf(auth) != nil && sessionOf(auth) == s.adminSession():
		what = "the session of the bootstrap admin"
	default:
		return
	}
	t.Fatalf("%s %s changed %s of the shared server %s, which every test of the server relies on: the test needs a server of its own (StartServer)",
		req.Method, p, what, s.Alias)
}

// ownServer fails the test when s is a shared server: what calls it acts on the whole server.
func (s *Server) ownServer(t testing.TB, what string) {
	t.Helper()
	if s.shared {
		t.Fatalf("%s on the shared server %s: the test needs a server of its own (StartServer)", what, s.Alias)
	}
}

// errShared is the error of a stop of a shared server, which serves every test of it.
func (s *Server) errShared(what string) error {
	return fmt.Errorf("%s the shared server %s: the test needs a server of its own (StartServer)", what, s.Alias)
}

// Stop stops the server container. A shared server refuses: the other tests of it run on.
func (s *Server) Stop(ctx context.Context, timeout *time.Duration) error {
	if s.shared {
		return s.errShared("stop")
	}
	return s.Container.Stop(ctx, timeout)
}

// Terminate removes the server container. A shared server refuses: stopSharedServers removes it
// after the run.
func (s *Server) Terminate(ctx context.Context, opts ...testcontainers.TerminateOption) error {
	if s.shared {
		return s.errShared("remove")
	}
	return s.Container.Terminate(ctx, opts...)
}

// bannerPasswordRe matches the "password: <pw>" line of the first-start admin banner; the
// value stops at whitespace or a box-drawing border character.
var bannerPasswordRe = regexp.MustCompile(`(?m)password:[ \t]*([^\s│|║┃*#]+)`)

// BannerPassword returns the random admin password the server printed on first start
// (no TR_BOOTSTRAP_ADMIN_*). It polls the logs briefly, since log delivery may lag /healthz.
func (s *Server) BannerPassword(t testing.TB) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		logs := s.Logs(t)
		if m := bannerPasswordRe.FindAllStringSubmatch(logs, -1); len(m) > 0 {
			return m[len(m)-1][1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no \"password: ...\" bootstrap banner in server logs:\n%s", logs)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// Exec runs "<engine CLI> exec -i <container> args..." on the host with stdin fed from the
// given string, returning the exit code and combined output. It goes through the real CLI
// (not the API) so piped-stdin behaviour matches what an operator gets.
func (s *Server) Exec(t testing.TB, stdin string, args ...string) (int, string) {
	t.Helper()
	s.ownServer(t, "a command in the server container")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	argv := append([]string{"exec", "-i", s.GetContainerID()}, args...)
	cmd := osexec.CommandContext(ctx, Engine.CLI, argv...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ee *osexec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), string(out)
		}
		t.Fatalf("%s %s: %v\n%s", Engine.CLI, strings.Join(argv, " "), err, out)
	}
	return 0, string(out)
}

// runContainer is testcontainers.Run for a container that publishes a port. Rootless Podman picks
// a free host port for each container, and two containers that start at the same moment can get
// the same port: the second start fails with "address already in use". runContainer removes that
// container and starts it again, up to five times.
// startSlots is how many containers create/start at once. Docker Desktop answers its API too late
// while dozens of containers start together; holding startSlots only for container startup (not
// client exit waits) keeps the engine responsive without starving server starts behind long-running
// client containers. clientSlots bounds how many one-shot client containers run at once.
var (
	startSlots  = make(chan struct{}, 6)
	clientSlots = make(chan struct{}, 8)
)

// runLimited starts a container in one of the startSlots: it waits for a free slot, then holds it
// until the container is started/ready or failed. Every container of the suite starts through it.
func runLimited(ctx context.Context, image string, opts ...testcontainers.ContainerCustomizer) (*testcontainers.DockerContainer, error) {
	select {
	case startSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-startSlots }()
	return testcontainers.Run(ctx, image, opts...)
}

func runContainer(ctx context.Context, image string, opts ...testcontainers.ContainerCustomizer) (*testcontainers.DockerContainer, error) {
	for attempt := 1; ; attempt++ {
		c, err := runLimited(ctx, image, opts...)
		if err == nil || attempt == 5 || !strings.Contains(err.Error(), "address already in use") {
			return c, err
		}
		if c != nil {
			_ = c.Terminate(ctx, testcontainers.StopTimeout(0))
		}
	}
}

// registerCleanup terminates c at test end, dumping its logs first if the test failed. The
// container is thrown away, so it is killed at once: a stop would wait the engine's 10 s for a main
// process that ignores SIGTERM (the `sleep infinity` of a client container, a shell as PID 1).
func registerCleanup(t testing.TB, c *testcontainers.DockerContainer, label string) {
	if c == nil {
		return
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("---- logs of %s ----\n%s", label, containerLogs(c))
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = c.Terminate(ctx, testcontainers.StopTimeout(0))
	})
}

func containerLogs(c testcontainers.Container) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rc, err := c.Logs(ctx)
	if err != nil {
		return "(logs unavailable: " + err.Error() + ")"
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

// Logs returns the server container's combined output so far. The log of a shared server holds
// every test's lines, so a test that reads the log has a server of its own.
func (s *Server) Logs(t testing.TB) string {
	t.Helper()
	s.ownServer(t, "a read of the server log")
	return containerLogs(s.Container)
}

// LogsThrough returns the server's output once it holds the access log line of every request that
// returned before the call. The server writes an access log line after the handler returns, and
// the engine delivers the output later still, so a client can hold the whole response before its
// line is readable. LogsThrough sends a marker request and waits for its line.
func (s *Server) LogsThrough(t testing.TB) string {
	t.Helper()
	mark := "/e2e-log-mark/" + RandName("m")
	resp, err := http.Get(s.URL + mark)
	if err != nil {
		t.Fatalf("log marker: %v", err)
	}
	resp.Body.Close()
	logs := s.Logs(t)
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(logs, `"path":"`+mark+`"`); logs = s.Logs(t) {
		if time.Now().After(deadline) {
			t.Fatalf("the access log line of %s did not appear in 30 s", mark)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return logs
}

// Restart stops the server container gracefully (SIGTERM) and starts it again, then waits for
// /healthz. The container keeps its /data, env and network alias; URL follows the new host port.
func (s *Server) Restart(t testing.TB) { t.Helper(); s.RestartAfter(t, nil) }

// RestartAfter is Restart that runs whileStopped (when non-nil) between stop and start, e.g. to
// edit the data volume.
func (s *Server) RestartAfter(t testing.TB, whileStopped func()) {
	t.Helper()
	s.ownServer(t, "a restart")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := s.Stop(ctx, nil); err != nil {
		t.Fatalf("stop server %s: %v", s.Alias, err)
	}
	if whileStopped != nil {
		whileStopped()
	}
	if err := s.Start(ctx); err != nil {
		t.Fatalf("start server %s again: %v\n%s", s.Alias, err, containerLogs(s.Container))
	}
	ep, err := s.PortEndpoint(ctx, "8080/tcp", "http")
	if err != nil {
		t.Fatalf("server endpoint after restart: %v", err)
	}
	s.URL = ep
}

// ---------------------------------------------------------------- data volumes

// volumeToolImage runs shell tools against a data volume. It is the curl client image, so the
// run pulls no extra image.
const volumeToolImage = "curlimages/curl:8.24.0"

// NewDataVolume returns the name of a new named volume for ServerOpts.DataVolume. The volume is
// removed at test end, after the containers that use it.
func NewDataVolume(t testing.TB) string {
	t.Helper()
	vol := RandName(e2erun.DataVolumePrefix)
	t.Cleanup(func() {
		if out, err := osexec.Command(Engine.CLI, "volume", "rm", "-f", vol).CombinedOutput(); err != nil {
			t.Errorf("remove volume %s: %v\n%s", vol, err, out)
		}
	})
	return vol
}

// VolumeExec runs script with sh as root in a throwaway container that mounts vol at /data,
// with files copied in first, and returns its output. A non-zero exit fails the test.
func VolumeExec(t testing.TB, vol, script string, files ...ContainerFile) string {
	t.Helper()
	files = append(files, ContainerFile{Path: "/volume.sh", Content: script})
	code, out := RunClient(t, volumeToolImage, ClientOpts{
		Cmd:     []string{"sh /volume.sh"},
		Files:   files,
		Mounts:  map[string]string{vol: "/data"},
		User:    "0",
		Timeout: 5 * time.Minute,
	})
	if code != 0 {
		t.Fatalf("volume %s: script exited %d:\n%s\n%s", vol, code, script, out)
	}
	return out
}

// exportDB copies the server database out of data volume vol, while the server is stopped, into
// a file of the test's temp folder (with its WAL beside it) and returns the path of the file.
func exportDB(t testing.TB, vol string) string {
	t.Helper()
	const export = `set -e
mkdir -p /out
cp /data/telesphorepo.db /out/db
if [ -f /data/telesphorepo.db-wal ]; then cp /data/telesphorepo.db-wal /out/wal; else : > /out/wal; fi
`
	r := RunClientResult(t, volumeToolImage, ClientOpts{
		Cmd:     []string{"sh /export.sh"},
		Files:   []ContainerFile{{Path: "/export.sh", Content: export}},
		Mounts:  map[string]string{vol: "/data"},
		User:    "0",
		Timeout: 5 * time.Minute,
	})
	if r.ExitCode != 0 {
		t.Fatalf("export database from %s: exit %d:\n%s", vol, r.ExitCode, r.Output)
	}
	file := filepath.Join(t.TempDir(), "telesphorepo.db")
	if err := os.WriteFile(file, r.ReadFile(t, "/out/db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if wal := r.ReadFile(t, "/out/wal"); len(wal) > 0 {
		if err := os.WriteFile(file+"-wal", wal, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

// editDB runs one statement on the server database in data volume vol, while the server is
// stopped: it copies the database out (exportDB), edits it with SQLite in the test process and
// copies it back with its owner and mode. The statement must change at least one row.
func editDB(t testing.TB, vol, query string, args ...any) {
	t.Helper()
	file := exportDB(t, vol)
	d, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Exec(query, args...)
	if err != nil {
		d.Close()
		t.Fatalf("edit database: %s: %v", query, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		d.Close()
		t.Fatalf("edit database: %s changed no row", query)
	}
	// Fold the WAL into the main file, so that one file carries the whole database.
	for _, pragma := range []string{"PRAGMA wal_checkpoint(TRUNCATE)", "PRAGMA journal_mode=DELETE"} {
		if _, err := d.Exec(pragma); err != nil {
			d.Close()
			t.Fatalf("edit database: %s: %v", pragma, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	VolumeExec(t, vol, `set -e
owner=$(stat -c %u:%g /data/telesphorepo.db)
cp /new.db /data/telesphorepo.db
chown "$owner" /data/telesphorepo.db
chmod 0600 /data/telesphorepo.db
rm -f /data/telesphorepo.db-wal /data/telesphorepo.db-shm
`, ContainerFile{Path: "/new.db", Content: string(b)})
}

var sha256sumLineRe = regexp.MustCompile(`(?m)^([0-9a-f]{64})  \./(\S+)$`)

// FSBlobs returns the SHA-256 of every blob of the fs store at /data/blobs on vol (the default
// fs root), keyed by storage key. A file that the server deletes while the list runs (the blob GC)
// is left out.
func FSBlobs(t testing.TB, vol string) map[string]string {
	t.Helper()
	out := VolumeExec(t, vol, "set -e\nif [ -d /data/blobs ]; then cd /data/blobs && find . -type f ! -name '.tmp-*' -exec sh -c 'for f; do sha256sum \"$f\" 2>/dev/null || [ ! -e \"$f\" ]; done' sh {} +; fi\n")
	blobs := map[string]string{}
	for _, m := range sha256sumLineRe.FindAllStringSubmatch(out, -1) {
		blobs[m[2]] = m[1]
	}
	return blobs
}

// FSBlobsWaitGone waits inside a single helper container until none of keys exist under
// /data/blobs on vol, or fails the test after timeout. Polling inside one container avoids
// spawning a fresh container every second while waiting on blob GC.
func FSBlobsWaitGone(t testing.TB, vol string, keys []string, timeout time.Duration) {
	t.Helper()
	var quoted []string
	for _, k := range keys {
		quoted = append(quoted, "'"+strings.ReplaceAll(k, "'", "'\\''")+"'")
	}
	secs := max(int(timeout/time.Second), 1)
	script := fmt.Sprintf(`set -e
deadline=$(( $(date +%%s) + %d ))
while true; do
	left=""
	for k in %s; do
		if [ -e "/data/blobs/$k" ]; then left="$left $k"; fi
	done
	if [ -z "$left" ]; then exit 0; fi
	if [ "$(date +%%s)" -ge "$deadline" ]; then
		echo "still present:$left"
		exit 1
	fi
	sleep 0.25
done
`, secs, strings.Join(quoted, " "))
	VolumeExec(t, vol, script)
}

// ---------------------------------------------------------------- storage moves

// Move is a storage move as the API returns it.
type Move struct {
	ID      int64          `json:"id"`
	State   string         `json:"state"`
	Total   int64          `json:"total"`
	Copied  int64          `json:"copied"`
	Skipped int64          `json:"skipped"`
	Failed  int64          `json:"failed"`
	Error   string         `json:"error"`
	Target  map[string]any `json:"target"`
	// TargetSettings are the target's storage settings by key, the secret as {set}.
	TargetSettings map[string]any `json:"target_settings"`
	DismissedAt    *string        `json:"dismissed_at"`
}

// MoveFailure is one row of GET /api/storage/moves/{id}/failures.
type MoveFailure struct {
	BlobID int64  `json:"blob_id"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// StartMove PATCHes /api/settings with a storage change and requires 202 {move}.
func (s *Server) StartMove(t testing.TB, patch map[string]any) Move {
	t.Helper()
	st, b := s.API(t, http.MethodPatch, "/api/settings", patch, s.Admin())
	if st != http.StatusAccepted {
		t.Fatalf("PATCH /api/settings (storage change): status %d, want 202: %s", st, b)
	}
	var out struct {
		Move Move `json:"move"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Move.ID == 0 {
		t.Fatalf("PATCH /api/settings: no move in 202 body %s (err %v)", b, err)
	}
	return out.Move
}

// GetMove fetches GET /api/storage/moves/{id}.
func (s *Server) GetMove(t testing.TB, id int64) Move {
	t.Helper()
	var m Move
	s.MustAPI(t, http.MethodGet, fmt.Sprintf("/api/storage/moves/%d", id), nil, s.Admin(), &m)
	return m
}

// WaitMove polls the move until it leaves the copying state and returns it. It fails the test
// when the move still copies after timeout.
func (s *Server) WaitMove(t testing.TB, id int64, timeout time.Duration) Move {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		m := s.GetMove(t, id)
		if m.State != "copying" {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("move %d still copying after %s: %+v", id, timeout, m)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// MoveFailures lists every failure row of the move, following the keyset pages.
func (s *Server) MoveFailures(t testing.TB, id int64) []MoveFailure {
	t.Helper()
	var all []MoveFailure
	after := ""
	for {
		var page struct {
			Items []MoveFailure `json:"items"`
			Next  *string       `json:"next"`
		}
		p := fmt.Sprintf("/api/storage/moves/%d/failures?limit=100", id)
		if after != "" {
			p += "&after=" + url.QueryEscape(after)
		}
		s.MustAPI(t, http.MethodGet, p, nil, s.Admin(), &page)
		all = append(all, page.Items...)
		if page.Next == nil || *page.Next == "" {
			return all
		}
		after = *page.Next
	}
}

// ---------------------------------------------------------------- HTTP / API

// Problem is the RFC 9457 problem document of an error answer under /api/ and /cli/.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
	Remedy *struct {
		Action string `json:"action"`
		URL    string `json:"url"`
		After  int    `json:"after"`
	} `json:"remedy"`
}

// RefusalCode returns the refusal code of a refusal answer of the access engine: the member
// "code" of the problem document under /api/, or of the {"error"} body on a format route.
func RefusalCode(b []byte) string {
	var r struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(b, &r)
	return r.Code
}

// Auth decorates a request with credentials. nil means anonymous.
type Auth interface{ apply(*http.Request) }

// Basic is HTTP Basic auth (use Basic{User: "x", Pass: token} for API tokens).
type Basic struct{ User, Pass string }

func (b Basic) apply(r *http.Request) { r.SetBasicAuth(b.User, b.Pass) }

// Session carries a cookie jar holding tr_session (see Server.Login). It sends the
// Sec-Fetch-Site header of a browser on the same origin, so http.CrossOriginProtection treats
// it like the web UI.
type Session struct {
	Jar http.CookieJar

	mu     sync.Mutex
	signIn func(t testing.TB) http.CookieJar // signs in on first use (Server.Admin); nil after
}

func (s *Session) apply(r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "" {
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	r.Header.Set("X-Telesphorepo-UI", "1") // the web UI's API client sends it
}

// Proof is the UI session Sess with a fresh second factor in the header X-Telesphorepo-Proof:
// "totp <code>", "passkey <base64url assertion>" or "grant <grant>" (the routes with the
// FreshFactor policy: device approval, manual publish sessions).
type Proof struct {
	Sess  *Session
	Value string
}

func (p Proof) apply(r *http.Request) {
	p.Sess.apply(r)
	r.Header.Set("X-Telesphorepo-Proof", p.Value)
}

// TOTPProof is sess with a fresh TOTP code of user as the proof.
func (s *Server) TOTPProof(t testing.TB, sess *Session, user string) Proof {
	t.Helper()
	return Proof{sess, "totp " + s.TOTPCode(t, user)}
}

// sessionOf returns the UI session that auth carries, or nil.
func sessionOf(auth Auth) *Session {
	switch a := auth.(type) {
	case *Session:
		return a
	case Proof:
		return a.Sess
	}
	return nil
}

// ready signs in a lazy session on its first use.
func (s *Session) ready(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.signIn != nil {
		s.Jar = s.signIn(t)
		s.signIn = nil
	}
}

// Admin returns the UI session of the bootstrap admin, signed in with the password and a TOTP
// code. Every API route that changes state, and every admin route, needs a UI session (spec
// "Auth model"). The first request signs in: the harness enrolls TOTP factors for the admin
// through the setup-only session, then signs in with both steps. The session is kept per server.
func (s *Server) Admin() *Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adminSess == nil {
		s.adminSess = &Session{signIn: func(t testing.TB) http.CookieJar {
			return s.LoginTOTP(t, s.AdminUser).Jar
		}}
	}
	return s.adminSess
}

// adminSession returns the session of Admin, nil before the first call of Admin.
func (s *Server) adminSession() *Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adminSess
}

// AdminBasic returns HTTP Basic credentials of the bootstrap admin: for format reads and the
// GET routes of the API that are not admin routes.
func (s *Server) AdminBasic() Basic { return Basic{s.AdminUser, s.AdminPass} }

// HTTPClient never follows redirects (S3 presigned redirects point at network-internal hosts).
func (s *Server) HTTPClient(auth Auth) *http.Client {
	c := &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if sess := sessionOf(auth); sess != nil {
		c.Jar = sess.Jar
	}
	return c
}

// NewRequest builds a request against s.URL+path.
func (s *Server) NewRequest(t testing.TB, method, path string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, s.URL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	return req
}

// Do sends req with auth and returns the response (body already read and closed) plus body bytes.
func (s *Server) Do(t testing.TB, req *http.Request, auth Auth) (*http.Response, []byte) {
	t.Helper()
	if sess := sessionOf(auth); sess != nil {
		sess.ready(t)
	}
	if auth != nil {
		auth.apply(req)
	}
	resp, err := s.HTTPClient(auth).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read body: %v", req.Method, req.URL.Path, err)
	}
	s.sharedGuard(t, req, resp.StatusCode, auth)
	return resp, b
}

// setSetting changes one setting as the admin. nil resets the setting to its default.
func setSetting(t testing.TB, s *Server, key string, value any) {
	t.Helper()
	s.MustAPI(t, http.MethodPatch, "/api/settings", map[string]any{key: value}, s.Admin(), nil)
}

// API sends a request to path (e.g. "/api/me"). body: nil, []byte, string, io.Reader, or any JSON-marshalable value.
func (s *Server) API(t testing.TB, method, path string, body any, auth Auth) (int, []byte) {
	t.Helper()
	var r io.Reader
	isJSON := false
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	case string:
		r = strings.NewReader(b)
	case io.Reader:
		r = b
	default:
		j, err := json.Marshal(b)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r, isJSON = bytes.NewReader(j), true
	}
	req := s.NewRequest(t, method, path, r)
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, b := s.Do(t, req, auth)
	return resp.StatusCode, b
}

// MustAPI is API that fails the test unless the status is 2xx; decodes JSON into out when non-nil.
func (s *Server) MustAPI(t testing.TB, method, path string, body any, auth Auth, out any) {
	t.Helper()
	st, b := s.API(t, method, path, body, auth)
	if st < 200 || st > 299 {
		t.Fatalf("%s %s: status %d: %s", method, path, st, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, path, b, err)
		}
	}
}

// Login performs POST /api/auth/login and returns a Session holding the cookie.
func (s *Server) Login(t testing.TB, user, pass string) *Session {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	sess := &Session{Jar: jar}
	s.MustAPI(t, http.MethodPost, "/api/auth/login", map[string]string{"username": user, "password": pass}, sess, nil)
	return sess
}

// SignIn returns a full UI session of user, the way the web UI signs in. A user without a
// second factor signs in with the password alone; a person who needs the second factor (a
// server permission, or a repository permission other than download and publish) and has none
// gets a setup-only session, so the harness then enrolls TOTP factors and signs in with both
// steps (LoginTOTP).
// A user with factors that the harness enrolled signs in with LoginTOTP. pass is remembered
// for later sign-ins.
func (s *Server) SignIn(t testing.TB, user, pass string) *Session {
	t.Helper()
	u := s.user(user)
	u.setPass(pass)
	if u.factorCount() > 0 {
		return s.LoginTOTP(t, user)
	}
	jar, _ := cookiejar.New(nil)
	sess := &Session{Jar: jar}
	var a struct {
		SecondFactor bool `json:"second_factor"`
		Session      *struct {
			SecondFactorRequired bool `json:"second_factor_required"`
		} `json:"session"`
	}
	s.MustAPI(t, http.MethodPost, "/api/auth/login", map[string]string{"username": user, "password": pass}, sess, &a)
	switch {
	case a.SecondFactor:
		t.Fatalf("harness: %s has a second factor that the harness did not enroll", user)
	case a.Session != nil && a.Session.SecondFactorRequired:
		return s.LoginTOTP(t, user)
	}
	return sess
}

// ServerPerms returns every server permission of the registry of s (GET /api/permissions), in
// registry order. A person with all of them is an administrator.
func (s *Server) ServerPerms(t testing.TB) []string {
	t.Helper()
	return s.registryPerms(t, "server")
}

// RepoPerms returns every repository permission of the registry of s, in registry order: the
// permissions that the All repositories permission holds on each repo.
func (s *Server) RepoPerms(t testing.TB) []string {
	t.Helper()
	return s.registryPerms(t, "repo")
}

// registryPerms returns the permissions of the subsystems of scope in GET /api/permissions.
func (s *Server) registryPerms(t testing.TB, scope string) []string {
	t.Helper()
	var reg struct {
		Subsystems []struct {
			Scope       string `json:"scope"`
			Permissions []struct {
				ID string `json:"id"`
			} `json:"permissions"`
		} `json:"subsystems"`
	}
	s.MustAPI(t, http.MethodGet, "/api/permissions", nil, nil, &reg)
	var perms []string
	for _, sub := range reg.Subsystems {
		if sub.Scope != scope {
			continue
		}
		for _, p := range sub.Permissions {
			perms = append(perms, p.ID)
		}
	}
	if len(perms) == 0 {
		t.Fatalf("GET /api/permissions: no %s permission", scope)
	}
	return perms
}

// CreateUser creates a local user with the server permissions perms (none for a plain user).
// The harness keeps the password, so the publish helpers can sign in as the user.
func (s *Server) CreateUser(t testing.TB, name, pass string, perms ...string) {
	t.Helper()
	s.MustAPI(t, http.MethodPost, "/api/users", map[string]any{"username": name, "password": pass, "permissions": nonNil(perms)}, s.Admin(), nil)
	s.user(name).setPass(pass)
}

// SetServerPerms replaces the server permissions of user with perms, as the bootstrap admin.
func (s *Server) SetServerPerms(t testing.TB, user string, perms ...string) {
	t.Helper()
	s.MustAPI(t, http.MethodPut, "/api/users/"+user+"/permissions", map[string]any{"permissions": nonNil(perms)}, s.Admin(), nil)
}

// nonNil returns xs, or an empty list for nil, so that JSON gets [] and not null.
func nonNil(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

func (s *Server) CreateRepo(t testing.TB, name, format string, anon bool, config map[string]any) {
	t.Helper()
	body := map[string]any{"name": name, "format": format, "anonymous_read": anon}
	if config != nil {
		body["config"] = config
	}
	s.MustAPI(t, http.MethodPost, "/api/repos", body, s.Admin(), nil)
}

// SetPerms sets the repository permissions of user on repo to perms (for example "repo.download",
// "repo.publish"), as the bootstrap admin. No perms removes every permission of user on repo.
func (s *Server) SetPerms(t testing.TB, repo, user string, perms ...string) {
	t.Helper()
	s.MustAPI(t, http.MethodPut, "/api/grants", map[string]any{"users": []string{user}, "repos": []string{repo}, "perms": nonNil(perms)}, s.Admin(), nil)
}

// CreateToken creates a read token for user (signed in to the UI with user/pass, see SignIn)
// and returns the secret.
func (s *Server) CreateToken(t testing.TB, user, pass, name string) string {
	t.Helper()
	var out struct {
		Token string `json:"token"`
	}
	s.MustAPI(t, http.MethodPost, "/api/tokens", map[string]any{"name": name}, s.SignIn(t, user, pass), &out)
	if out.Token == "" {
		t.Fatal("CreateToken: empty token in response")
	}
	return out.Token
}

// WaitDebianIndexed polls /api/repos/{repo}/status until pending == 0 (60s timeout).
func (s *Server) WaitDebianIndexed(t testing.TB, repo string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		var st struct {
			Pending int64 `json:"pending"`
		}
		s.MustAPI(t, http.MethodGet, "/api/repos/"+repo+"/status", nil, s.AdminBasic(), &st)
		if st.Pending == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("debian repo %s: still %d pending after 60s", repo, st.Pending)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// DebianKey returns the armored public signing key of Debian repo at /debian/{repo}/key.asc,
// read with auth (nil for an anonymous-read repo).
func (s *Server) DebianKey(t testing.TB, repo string, auth Auth) string {
	t.Helper()
	resp, b := s.Do(t, s.NewRequest(t, http.MethodGet, "/debian/"+repo+"/key.asc", nil), auth)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "BEGIN PGP PUBLIC KEY BLOCK") {
		t.Fatalf("GET /debian/%s/key.asc: status %d: %s", repo, resp.StatusCode, b)
	}
	if strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatalf("GET /debian/%s/key.asc exposes private key material", repo)
	}
	return string(b)
}

// randNameBytes is the number of random bytes of RandName.
const randNameBytes = e2erun.RandNameBytes

// RandName returns prefix-<hex of randNameBytes random bytes>, safe for repo, user and alias names.
func RandName(prefix string) string { return prefix + "-" + randHex(randNameBytes) }

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------------------------------------------------------------- S3

type S3Target struct {
	Endpoint     string // reachable from containers on TestNetwork
	HostEndpoint string // reachable from the test process
	Region       string
	Bucket       string
	AccessKey    string
	SecretKey    string
	Prefix       string // unique per target, no trailing slash
	PathStyle    bool
}

// ServerEnv returns the TR_* variables pointing the server at this target.
func (s *S3Target) ServerEnv() map[string]string {
	return map[string]string{
		"TR_STORAGE":              "s3",
		"TR_S3_ENDPOINT":          s.Endpoint,
		"TR_S3_REGION":            s.Region,
		"TR_S3_BUCKET":            s.Bucket,
		"TR_S3_ACCESS_KEY_ID":     s.AccessKey,
		"TR_S3_SECRET_ACCESS_KEY": s.SecretKey,
		"TR_S3_PREFIX":            s.Prefix,
		"TR_S3_PATH_STYLE":        fmt.Sprint(s.PathStyle),
	}
}

// Client returns an S3 client for test-side checks, using HostEndpoint.
func (s *S3Target) Client() *s3.Client {
	cfg := aws.Config{Region: s.Region, Credentials: credentials.NewStaticCredentialsProvider(s.AccessKey, s.SecretKey, "")}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(s.HostEndpoint)
		o.UsePathStyle = s.PathStyle
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
}

// ListKeys returns all object keys under the target's Prefix (full keys, prefix included).
func (s *S3Target) ListKeys(t testing.TB) []string {
	t.Helper()
	keys, err := s.listKeys(context.Background())
	if err != nil {
		t.Fatalf("list s3 keys: %v", err)
	}
	return keys
}

func (s *S3Target) listKeys(ctx context.Context) ([]string, error) {
	var keys []string
	p := s3.NewListObjectsV2Paginator(s.Client(), &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: aws.String(s.Prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	return keys, nil
}

// Blobs returns the SHA-256 of every object under the target's Prefix, keyed by storage key
// (the object key without Prefix).
func (s *S3Target) Blobs(t testing.TB) map[string]string {
	t.Helper()
	ctx := context.Background()
	c := s.Client()
	blobs := map[string]string{}
	for _, k := range s.ListKeys(t) {
		obj, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(k)})
		var gone *s3types.NoSuchKey
		if errors.As(err, &gone) {
			continue // the blob GC deleted it after the list
		}
		if err != nil {
			t.Fatalf("get s3 object %s: %v", k, err)
		}
		h := sha256.New()
		_, err = io.Copy(h, obj.Body)
		obj.Body.Close()
		if err != nil {
			t.Fatalf("read s3 object %s: %v", k, err)
		}
		blobs[strings.TrimPrefix(k, s.Prefix+"/")] = hex.EncodeToString(h.Sum(nil))
	}
	return blobs
}

const (
	seaweedAlias  = "seaweedfs"
	seaweedAccess = "e2eaccesskey"
	seaweedSecret = "e2esecretkey0123456789"
)

var seaweed struct {
	once sync.Once
	c    testcontainers.Container
	host string
	err  error
}

func stopSharedSeaweed() {
	if seaweed.c != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = seaweed.c.Terminate(ctx, testcontainers.StopTimeout(0))
	}
}

func startSharedSeaweed() {
	c, host, err := runSeaweed(context.Background(), seaweedAlias)
	if c != nil {
		seaweed.c = c
	}
	seaweed.host, seaweed.err = host, err
}

// runSeaweed starts a SeaweedFS S3 gateway on TestNetwork under alias and returns it with the
// host address of its S3 port.
func runSeaweed(ctx context.Context, alias string) (*testcontainers.DockerContainer, string, error) {
	img := os.Getenv("E2E_SEAWEEDFS_IMAGE")
	if img == "" {
		img = "chrislusf/seaweedfs:4.58"
	}
	s3conf := fmt.Sprintf(`{"identities":[{"name":"e2e","credentials":[{"accessKey":%q,"secretKey":%q}],"actions":["Admin","Read","Write","List","Tagging"]}]}`, seaweedAccess, seaweedSecret)
	var c *testcontainers.DockerContainer
	var err error
	for attempt := range 2 {
		c, err = runContainer(ctx, img,
			e2eContainer,
			// Each test bucket is a SeaweedFS collection, and a collection grows 7 volumes on its first
			// write. The default of 8 volumes (of 30 GB each) runs out after a few buckets, and later
			// writes answer 500 "no free volumes left". Small volumes and a high limit fit a whole run.
			testcontainers.WithCmd("server", "-s3", "-s3.port=8333", "-s3.config=/etc/seaweedfs/s3.json",
				"-master.volumeSizeLimitMB=32", "-volume.max=2000"),
			testcontainers.WithExposedPorts("8333/tcp"),
			testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(s3conf), ContainerFilePath: "/etc/seaweedfs/s3.json", FileMode: 0o644}),
			network.WithNetwork([]string{alias}, TestNetwork),
			testcontainers.WithWaitStrategyAndDeadline(30*time.Second,
				wait.ForHTTP("/").WithPort("8333/tcp").WithStatusCodeMatcher(func(status int) bool { return status > 0 }).
					WithPollInterval(50*time.Millisecond).WithStartupTimeout(30*time.Second)),
		)
		if err == nil {
			break
		}
		if attempt == 0 && c != nil {
			tctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			_ = c.Terminate(tctx, testcontainers.StopTimeout(0))
			cancel()
			c = nil
		}
	}
	if err != nil {
		err = fmt.Errorf("start seaweedfs: %w", err)
		if c != nil {
			err = fmt.Errorf("%w\n%s", err, containerLogs(c))
		}
		return c, "", err
	}
	host, err := c.PortEndpoint(ctx, "8333/tcp", "http")
	return c, host, err
}

// StartSeaweedFS returns a target on the run-wide SeaweedFS S3 gateway (started on first use)
// with a fresh bucket and a unique prefix.
func StartSeaweedFS(t testing.TB) *S3Target {
	t.Helper()
	seaweed.once.Do(startSharedSeaweed)
	if seaweed.err != nil {
		t.Fatal(seaweed.err)
	}
	return seaweedTarget(t, seaweed.c, seaweedAlias, seaweed.host)
}

// OwnSeaweedFS is a SeaweedFS S3 gateway of one test with one target on it, for a test that
// pauses the gateway: a pause of the run-wide gateway would hold the other tests too.
type OwnSeaweedFS struct {
	*S3Target
	c      *testcontainers.DockerContainer
	paused bool
}

// StartOwnSeaweedFS starts a SeaweedFS S3 gateway for t alone and returns a target on it. The
// gateway is unpaused, then removed, at test end.
func StartOwnSeaweedFS(t testing.TB) *OwnSeaweedFS {
	t.Helper()
	return StartOwnSeaweedFSAt(t, RandName(seaweedAlias))
}

// StartOwnSeaweedFSAt is StartOwnSeaweedFS with the network alias alias: a test that needs the S3
// endpoint to have a certain host (the host of an R2 endpoint) names it.
func StartOwnSeaweedFSAt(t testing.TB, alias string) *OwnSeaweedFS {
	t.Helper()
	c, host, err := runSeaweed(context.Background(), alias)
	registerCleanup(t, c, "seaweedfs "+alias)
	if err != nil {
		t.Fatal(err)
	}
	o := &OwnSeaweedFS{c: c}
	t.Cleanup(func() {
		if o.paused {
			o.Unpause(t)
		}
	})
	o.S3Target = seaweedTarget(t, c, alias, host)
	return o
}

// Pause freezes every process of the gateway (the pause of the container engine): a request to
// it waits for an answer until Unpause.
func (o *OwnSeaweedFS) Pause(t testing.TB) {
	t.Helper()
	o.engine(t, "pause", func(ctx context.Context, dc *testcontainers.DockerClient, id string) error {
		_, err := dc.ContainerPause(ctx, id, client.ContainerPauseOptions{})
		return err
	})
	o.paused = true
}

// Unpause lets the gateway run again after Pause.
func (o *OwnSeaweedFS) Unpause(t testing.TB) {
	t.Helper()
	o.engine(t, "unpause", func(ctx context.Context, dc *testcontainers.DockerClient, id string) error {
		_, err := dc.ContainerUnpause(ctx, id, client.ContainerUnpauseOptions{})
		return err
	})
	o.paused = false
}

// engine runs fn on the gateway's container through the API of the container engine, which
// answers in milliseconds where its CLI takes a process start.
func (o *OwnSeaweedFS) engine(t testing.TB, what string, fn func(ctx context.Context, dc *testcontainers.DockerClient, id string) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dc, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		t.Fatalf("%s seaweedfs: container engine client: %v", what, err)
	}
	defer dc.Close()
	if err := fn(ctx, dc, o.c.GetContainerID()); err != nil {
		t.Fatalf("%s seaweedfs: %v", what, err)
	}
}

// seaweedTarget returns a target with a fresh bucket and a unique prefix on the gateway c, which
// containers on TestNetwork reach at alias and the test process at host.
func seaweedTarget(t testing.TB, c testcontainers.Container, alias, host string) *S3Target {
	t.Helper()
	tg := &S3Target{
		Endpoint:     "http://" + alias + ":8333",
		HostEndpoint: host,
		Region:       "us-east-1",
		Bucket:       RandName("e2e"),
		AccessKey:    seaweedAccess,
		SecretKey:    seaweedSecret,
		Prefix:       "e2e/" + RunID + "/" + randHex(4),
		PathStyle:    true,
	}
	// The gateway accepts connections before the filer is ready; retry bucket creation.
	deadline := time.Now().Add(90 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := tg.Client().CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &tg.Bucket})
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("seaweedfs create bucket %s: %v", tg.Bucket, err)
		}
		time.Sleep(time.Second)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("---- last lines of the SeaweedFS log ----\n%s", tail(containerLogs(c), 100))
		}
	})
	return tg
}

// tail returns the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// ForEachStorage runs fn as subtests "fs" and "seaweedfs". fn starts its server with ServerFor
// (both subtests get shared servers when opts are unmodified), or with StartServer when it needs
// its own on both (which allocates a dedicated SeaweedFS bucket on S3).
func ForEachStorage(t *testing.T, fn func(t *testing.T, opts ServerOpts)) {
	t.Run("fs", func(t *testing.T) { t.Parallel(); fn(t, ServerOpts{Storage: "fs"}) })
	t.Run("seaweedfs", func(t *testing.T) { t.Parallel(); fn(t, ServerOpts{Storage: "s3"}) })
}

// OnLocalDisk runs fn once, on the local disk store. A test whose subject is not the store takes
// it: the byte path of each format, the redirects of S3, the blob GC and the uploads run on both
// stores in their own tests (ForEachStorage). A delete writes rows only, so it runs here. fn
// takes a shared server with ServerFor, or starts its own with StartServer.
func OnLocalDisk(t *testing.T, fn func(t *testing.T, opts ServerOpts)) {
	fn(t, ServerOpts{Storage: "fs"})
}

// ---------------------------------------------------------------- client containers

// ContainerFile is a file copied into a container before it starts.
type ContainerFile struct {
	Content  string
	Path     string
	Mode     int64  // default 0644
	HostPath string // a file of the host to copy, in place of Content
}

func (f ContainerFile) tc() testcontainers.ContainerFile {
	mode := f.Mode
	if mode == 0 {
		mode = 0o644
	}
	if f.HostPath != "" {
		return testcontainers.ContainerFile{HostFilePath: f.HostPath, ContainerFilePath: f.Path, FileMode: mode}
	}
	return testcontainers.ContainerFile{Reader: strings.NewReader(f.Content), ContainerFilePath: f.Path, FileMode: mode}
}

type ClientOpts struct {
	Cmd        []string // joined with spaces and run via sh -c
	Files      []ContainerFile
	Env        map[string]string
	Mounts     map[string]string // named volume -> container path (e.g. M2Volume: "/root/.m2")
	WorkingDir string
	User       string
	Timeout    time.Duration // default 10m
	Privileged bool          // run the container privileged (e.g. Docker in Docker)
	// NoShell runs the image's own entrypoint; Cmd, when set, is its command (the arguments of the
	// entrypoint, not joined), else the image's own command.
	NoShell bool
}

// ClientResult is a finished client container; it is removed at test end.
type ClientResult struct {
	ExitCode  int
	Output    string
	container testcontainers.Container
}

// ReadFile copies a file out of the (stopped) client container.
func (r *ClientResult) ReadFile(t testing.TB, path string) []byte {
	t.Helper()
	rc, err := r.container.CopyFileFromContainer(context.Background(), path)
	if err != nil {
		t.Fatalf("copy %s from client container: %v", path, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %s from client container: %v", path, err)
	}
	return b
}

// mavenFileLocks makes Maven lock the local repository with files, so the parallel tests that
// share M2Volume never write the same file at once. Maven's default locks hold in one JVM only.
const mavenFileLocks = "-Daether.syncContext.named.factory=file-lock -Daether.syncContext.named.nameMapper=file-gav"

// clientEnv is the env of a client container: opts.Env, with mavenFileLocks in MAVEN_OPTS when the
// container mounts M2Volume.
func clientEnv(opts ClientOpts) map[string]string {
	env := map[string]string{}
	for k, v := range opts.Env {
		env[k] = v
	}
	if _, ok := opts.Mounts[M2Volume]; ok {
		env["MAVEN_OPTS"] = strings.TrimSpace(env["MAVEN_OPTS"] + " " + mavenFileLocks)
	}
	return env
}

// RunClient runs image with opts.Cmd on TestNetwork, waits for exit and returns exit code and combined output.
func RunClient(t testing.TB, image string, opts ClientOpts) (int, string) {
	t.Helper()
	r := RunClientResult(t, image, opts)
	return r.ExitCode, r.Output
}

// RunClientResult is RunClient that also allows copying files out of the finished container.
func RunClientResult(t testing.TB, image string, opts ClientOpts) *ClientResult {
	t.Helper()
	ctx := context.Background()
	if opts.Timeout == 0 {
		opts.Timeout = 10 * time.Minute
	}
	clientSlots <- struct{}{}
	defer func() { <-clientSlots }()
	files := make([]testcontainers.ContainerFile, len(opts.Files))
	for i, f := range opts.Files {
		files[i] = f.tc()
	}
	var mounts []testcontainers.ContainerMount
	for vol, target := range opts.Mounts {
		mounts = append(mounts, testcontainers.VolumeMount(vol, testcontainers.ContainerMountTarget(target)))
	}
	var customizers []testcontainers.ContainerCustomizer
	switch {
	case !opts.NoShell:
		// One stream: the container log does not keep the order of stdout and stderr, so a script's
		// stderr goes to its stdout.
		customizers = append(customizers, testcontainers.WithEntrypoint("sh", "-c"), testcontainers.WithCmd("exec 2>&1; "+strings.Join(opts.Cmd, " ")))
	case len(opts.Cmd) > 0:
		customizers = append(customizers, testcontainers.WithCmd(opts.Cmd...))
	}
	if opts.Privileged {
		customizers = append(customizers, testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) { hc.Privileged = true }))
	}
	customizers = append(customizers,
		testcontainers.WithEnv(clientEnv(opts)),
		testcontainers.WithFiles(files...),
		testcontainers.WithMounts(mounts...),
		network.WithNetwork(nil, TestNetwork),
		testcontainers.WithConfigModifier(func(c *container.Config) {
			if opts.WorkingDir != "" {
				c.WorkingDir = opts.WorkingDir
			}
			if opts.User != "" {
				c.User = opts.User
			}
		}),
	)
	// Start under startSlots without wait.ForExit so startSlots is released as soon as the
	// container is running; clientSlots bounds concurrent client execution.
	c, err := runLimited(ctx, image, append(customizers, e2eContainer)...)
	registerCleanup(t, c, "client "+image)
	if err != nil {
		out := ""
		if c != nil {
			out = containerLogs(c)
		}
		t.Fatalf("run client %s: %v\n%s", image, err, out)
	}
	waitCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	if err := wait.ForExit().WithPollInterval(100*time.Millisecond).WaitUntilReady(waitCtx, c); err != nil {
		t.Fatalf("run client %s: %v\n%s", image, err, containerLogs(c))
	}
	st, err := c.State(ctx)
	if err != nil {
		t.Fatalf("client state: %v", err)
	}
	return &ClientResult{ExitCode: st.ExitCode, Output: containerLogs(c), container: c}
}

// ---------------------------------------------------------------- publisher credentials

// Every write on a format route needs a publish session. The harness gets one the way a
// developer does: it enrolls a TOTP factor for the user (it computes the codes itself), signs in
// with both steps, enrolls an Ed25519 device key through the device flow, approves it, and then
// mints a session per publish with a signed challenge. Reads keep using passwords and read
// tokens.

// harnessUser is what the harness knows about one user of one server. The tests of a shared
// server use its bootstrap admin at the same time, so the record is locked.
type harnessUser struct {
	mu      sync.Mutex // guards pass, factors and the steps of each factor
	pass    string
	factors []*totpFactor // TOTP factors the harness enrolled; empty until EnrollTOTP

	enroll sync.Mutex // held while LoginTOTP enrolls the factors, so they are enrolled once
	setup  sync.Mutex // held while the device is enrolled, so one is enrolled
	device *Device
}

func (u *harnessUser) setPass(pass string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pass = pass
}

func (u *harnessUser) factorCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.factors)
}

// totpFactor is one enrolled TOTP factor. The server refuses a step that was used once with the
// same factor, so the harness tracks the last step it used.
type totpFactor struct {
	secret   string // base32
	lastStep int64
}

// totpFactors is how many TOTP factors EnrollTOTP enrolls per user. Each factor gives one fresh
// code per 30 s step, so several factors let a test sign in, approve and mint without waiting
// for the next step.
const totpFactors = 6

// user returns the harness record of name, creating an empty one. The bootstrap admin's
// record starts with the admin password.
func (s *Server) user(name string) *harnessUser {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users == nil {
		s.users = map[string]*harnessUser{}
	}
	u := s.users[name]
	if u == nil {
		u = &harnessUser{}
		if name == s.AdminUser {
			u.pass = s.AdminPass
		}
		s.users[name] = u
	}
	return u
}

// Password returns the password the harness created user with.
func (s *Server) Password(t testing.TB, user string) string {
	t.Helper()
	u := s.user(user)
	u.mu.Lock()
	pass := u.pass
	u.mu.Unlock()
	if pass == "" {
		t.Fatalf("harness: no password known for user %q (create the user with Server.CreateUser)", user)
	}
	return pass
}

// EnrollTOTP adds totpFactors TOTP factors to user through the API. It signs in with the
// password only, so a person who needs the second factor must not have one yet (the session of
// such a person without one reaches the setup routes); the factors are added one after the
// other on it, each after the first with a proof of one added before.
func (s *Server) EnrollTOTP(t testing.TB, user string) {
	t.Helper()
	u := s.user(user)
	sess := s.Login(t, user, s.Password(t, user))
	type totpSetup struct {
		SetupID string `json:"setup_id"`
		Secret  string `json:"secret"`
	}
	// When the user has no confirmed factor yet, begin all setups before confirming any of them:
	// /api/security/totp/begin needs no proof until a factor is confirmed, and /totp/confirm never
	// needs one. That leaves every factor with an unused next-step code instead of burning N-1
	// factors on enrollment proofs (which would force a 30 s TOTP wait on the second call).
	if u.factorCount() == 0 {
		setups := make([]totpSetup, totpFactors)
		for i := range setups {
			s.MustAPI(t, http.MethodPost, "/api/security/totp/begin", map[string]string{"name": fmt.Sprintf("e2e %d", i+1)}, sess, &setups[i])
			if setups[i].Secret == "" || setups[i].SetupID == "" {
				t.Fatalf("POST /api/security/totp/begin for %s: no setup_id or secret in the answer", user)
			}
		}
		for _, setup := range setups {
			f := &totpFactor{secret: setup.Secret}
			s.MustAPI(t, http.MethodPost, "/api/security/totp/confirm", map[string]string{"setup_id": setup.SetupID, "code": totpAt(t, f.secret, f.next())}, sess, nil)
			u.mu.Lock()
			u.factors = append(u.factors, f)
			u.mu.Unlock()
		}
		return
	}
	for i := range totpFactors {
		var setup totpSetup
		s.MustAPI(t, http.MethodPost, "/api/security/totp/begin", map[string]string{"name": fmt.Sprintf("e2e %d", i+1)}, s.TOTPProof(t, sess, user), &setup)
		if setup.Secret == "" || setup.SetupID == "" {
			t.Fatalf("POST /api/security/totp/begin for %s: no setup_id or secret in the answer", user)
		}
		f := &totpFactor{secret: setup.Secret}
		s.MustAPI(t, http.MethodPost, "/api/security/totp/confirm", map[string]string{"setup_id": setup.SetupID, "code": totpAt(t, f.secret, f.next())}, sess, nil)
		u.mu.Lock()
		u.factors = append(u.factors, f)
		u.mu.Unlock()
	}
}

// TOTPCode returns a TOTP code of user for a step that the harness has not used with the
// chosen factor yet: of the factors, the one whose last used step is the oldest. It takes the
// step under the lock of the user, so tests that use the admin of a shared server at once never
// get the same one.
func (s *Server) TOTPCode(t testing.TB, user string) string {
	t.Helper()
	u := s.user(user)
	u.mu.Lock()
	if len(u.factors) == 0 {
		u.mu.Unlock()
		t.Fatalf("harness: user %q has no TOTP factor (use Server.EnrollTOTP)", user)
	}
	best := u.factors[0]
	for _, f := range u.factors[1:] {
		if f.lastStep < best.lastStep {
			best = f
		}
	}
	step := best.next()
	u.mu.Unlock()
	return totpAt(t, best.secret, step)
}

// next takes the first step of f after its last used one, the current step at the earliest, and
// marks it used. The caller holds the lock of the user of f, or f is not in the record yet.
func (f *totpFactor) next() int64 {
	f.lastStep = max(f.lastStep+1, time.Now().Unix()/30)
	return f.lastStep
}

// totpAt waits until step may be used and returns the code of secret for it. The server accepts
// one step either side of its clock, so the harness uses the current step or the next one, and
// waits for a later one. It keeps 3 s of margin at step boundaries for clock skew between the
// host and the server container: the next step waits until 3 s into the current one.
func totpAt(t testing.TB, secret string, step int64) string {
	t.Helper()
	const margin = 3
	time.Sleep(time.Until(time.Unix((step-1)*30+margin, 0)))
	code, err := totp.GenerateCodeCustom(secret, time.Unix(step*30, 0), totp.ValidateOpts{
		Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		t.Fatalf("TOTP code: %v", err)
	}
	return code
}

// LoginTOTP enrolls TOTP factors for user when the harness has none, signs in and returns the
// full session. A person who needs the second factor signs in with the password and then a TOTP
// code; any other user signs in with the password alone and keeps the factors for
// approvals and manual sessions.
func (s *Server) LoginTOTP(t testing.TB, user string) *Session {
	t.Helper()
	s.enrollOnce(t, user)
	jar, _ := cookiejar.New(nil)
	sess := &Session{Jar: jar}
	var step struct {
		SecondFactor bool `json:"second_factor"`
	}
	s.MustAPI(t, http.MethodPost, "/api/auth/login", map[string]string{"username": user, "password": s.Password(t, user)}, sess, &step)
	if step.SecondFactor {
		s.MustAPI(t, http.MethodPost, "/api/auth/login/second", map[string]string{"totp_code": s.TOTPCode(t, user)}, sess, nil)
	}
	return sess
}

// enrollOnce enrolls TOTP factors for user when the harness has none, once however many tests
// sign the user in at the same time (the admin of a shared server).
func (s *Server) enrollOnce(t testing.TB, user string) {
	t.Helper()
	u := s.user(user)
	u.enroll.Lock()
	defer u.enroll.Unlock()
	if u.factorCount() == 0 {
		s.EnrollTOTP(t, user)
	}
}

// Device is an enrolled device key.
type Device struct {
	ID   int64
	User string
	Key  ed25519.PrivateKey
}

// Enrollment is the answer of POST /api/devices/enroll.
type Enrollment struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// b64 is the encoding of device keys, nonces and signatures on the wire.
func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// StartEnrollment generates an Ed25519 key and starts the device flow for it, without auth. The
// device flow allows each client address 10 enrollments and then one every 30 s
// (internal/publish/cleanup.go), and every test of a shared server comes from the one address of
// the host, so a shared server refuses it: PublishToken sets a device up there with a setup code.
func (s *Server) StartEnrollment(t testing.TB, name string) (Enrollment, ed25519.PrivateKey) {
	t.Helper()
	s.ownServer(t, "the device flow")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var en Enrollment
	s.MustAPI(t, http.MethodPost, "/api/devices/enroll", map[string]string{"name": name, "public_key": b64(pub)}, nil, &en)
	if en.DeviceCode == "" || en.UserCode == "" {
		t.Fatalf("POST /api/devices/enroll: incomplete answer %+v", en)
	}
	return en, priv
}

// PollAnswer is the answer of POST /api/devices/enroll/poll: a device id and the user name of its
// owner, or a problem document whose detail is an RFC 8628 error code.
type PollAnswer struct {
	DeviceID int64  `json:"device_id"`
	User     string `json:"user"`
	Error    string `json:"detail"`
}

// PollEnrollment polls the device flow once.
func (s *Server) PollEnrollment(t testing.TB, deviceCode string) (int, PollAnswer) {
	t.Helper()
	st, b := s.API(t, http.MethodPost, "/api/devices/enroll/poll", map[string]string{"device_code": deviceCode}, nil)
	var a PollAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatalf("POST /api/devices/enroll/poll: status %d, decode %s: %v", st, b, err)
	}
	return st, a
}

// ApproveEnrollment approves userCode as user with a fresh TOTP code.
func (s *Server) ApproveEnrollment(t testing.TB, sess *Session, user, userCode string) (int, []byte) {
	t.Helper()
	return s.API(t, http.MethodPost, "/api/devices/approve", map[string]string{"user_code": userCode}, s.TOTPProof(t, sess, user))
}

// EnrollDevice enrolls a new device key for user the real way: start the flow, sign in with
// both factors, approve with a fresh code, poll for the device id.
func (s *Server) EnrollDevice(t testing.TB, user string) *Device {
	t.Helper()
	en, key := s.StartEnrollment(t, "e2e "+user)
	sess := s.LoginTOTP(t, user)
	if st, b := s.ApproveEnrollment(t, sess, user, en.UserCode); st/100 != 2 {
		t.Fatalf("approve device of %s: status %d: %s", user, st, b)
	}
	st, a := s.PollEnrollment(t, en.DeviceCode)
	if st != http.StatusOK || a.DeviceID == 0 {
		t.Fatalf("poll after approval: status %d, answer %+v", st, a)
	}
	return &Device{ID: a.DeviceID, User: user, Key: key}
}

// device returns the cached device of user, enrolling it on first use.
func (s *Server) device(t testing.TB, user string) *Device {
	t.Helper()
	return s.deviceFor(t, user, "")
}

// deviceFor is device for a publish to repo. On a shared server the harness sets the device up
// with a setup code of repo (SetupDevice), since the device flow is not for a shared server
// (StartEnrollment): there device, which knows no repo, finds a device only after a publish of
// the user.
func (s *Server) deviceFor(t testing.TB, user, repo string) *Device {
	t.Helper()
	u := s.user(user)
	u.setup.Lock()
	defer u.setup.Unlock()
	if u.device == nil {
		if s.shared && repo != "" {
			u.device = s.SetupDevice(t, user, repo)
		} else {
			u.device = s.EnrollDevice(t, user)
		}
	}
	return u.device
}

// SetupDevice sets up a new device key for user with a setup code of repo, the way telesphorepo
// setup does: POST /api/devices/setup with the code and the public key.
func (s *Server) SetupDevice(t testing.TB, user, repo string) *Device {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := s.NewSetupCode(t, user, repo)
	var res struct {
		DeviceID int64  `json:"device_id"`
		User     string `json:"user"`
	}
	s.MustAPI(t, http.MethodPost, "/api/devices/setup", map[string]string{"code": c.Code, "name": "e2e " + user, "public_key": b64(pub)}, nil, &res)
	if res.DeviceID == 0 || res.User != user {
		t.Fatalf("POST /api/devices/setup for %s on %s: device %d of %q, want a device of %s", user, repo, res.DeviceID, res.User, user)
	}
	return &Device{ID: res.DeviceID, User: user, Key: key}
}

// Challenge asks for a publish nonce for device id. A 429 with the remedy retry is asked again
// after its wait, as the CLI does: the server gives each client address a budget of challenges
// (internal/publish/api.go), which the tests of a shared server share.
func (s *Server) Challenge(t testing.TB, deviceID int64) string {
	t.Helper()
	var c struct {
		Nonce string `json:"nonce"`
	}
	for deadline := time.Now().Add(time.Minute); ; {
		st, b := s.API(t, http.MethodPost, "/api/publish/challenge", map[string]any{"device_id": deviceID}, nil)
		var p Problem
		if st == http.StatusTooManyRequests && json.Unmarshal(b, &p) == nil && p.Remedy != nil && p.Remedy.Action == "retry" {
			if wait := time.Duration(max(p.Remedy.After, 1)) * time.Second; time.Now().Add(wait).Before(deadline) {
				time.Sleep(wait)
				continue
			}
		}
		if st/100 != 2 || json.Unmarshal(b, &c) != nil || c.Nonce == "" {
			t.Fatalf("POST /api/publish/challenge: status %d: %s, want a nonce", st, b)
		}
		return c.Nonce
	}
}

// Sign signs the mint message of nonce and repo with the device key.
func (d *Device) Sign(nonce, repo string) string {
	msg := "telesphorepo publish v1\n" + nonce + "\n" + strconv.FormatInt(d.ID, 10) + "\n" + repo
	return b64(ed25519.Sign(d.Key, []byte(msg)))
}

// MintWith sends POST /api/publish/sessions with the given proof.
func (s *Server) MintWith(t testing.TB, deviceID int64, repo, nonce, signature string) (int, []byte) {
	t.Helper()
	return s.API(t, http.MethodPost, "/api/publish/sessions",
		map[string]any{"device_id": deviceID, "repo": repo, "nonce": nonce, "signature": signature}, nil)
}

// Mint asks for a challenge and mints a session for repo with device d.
func (s *Server) Mint(t testing.TB, d *Device, repo string) (int, []byte) {
	t.Helper()
	nonce := s.Challenge(t, d.ID)
	return s.MintWith(t, d.ID, repo, nonce, d.Sign(nonce, repo))
}

// PublishSession is a minted session as the API returns it.
type PublishSession struct {
	ID         string // the {id} of DELETE /api/publish/sessions/{id}
	Token      string
	Repo       string
	ExpiresAt  time.Time
	RenewalKey string
}

// Auth returns Basic credentials that carry the session token.
func (p PublishSession) Auth() Basic { return Basic{User: "publisher", Pass: p.Token} }

// ParseSession decodes a mint answer {id, token, repo, expires_at}.
func ParseSession(t testing.TB, b []byte) PublishSession {
	t.Helper()
	var raw struct {
		ID         json.RawMessage `json:"id"`
		Token      string          `json:"token"`
		Repo       string          `json:"repo"`
		ExpiresAt  time.Time       `json:"expires_at"`
		RenewalKey string          `json:"renewal_key"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("decode publish session %s: %v", b, err)
	}
	if !strings.HasPrefix(raw.Token, "trs_") || len(raw.ID) == 0 {
		t.Fatalf("publish session answer %s: want an id and a trs_ token", b)
	}
	return PublishSession{
		ID: strings.Trim(string(raw.ID), `"`), Token: raw.Token, Repo: raw.Repo,
		ExpiresAt: raw.ExpiresAt, RenewalKey: raw.RenewalKey,
	}
}

// mustSession returns a function that fails the test unless st is 2xx and decodes the session,
// so that a mint call's results pass straight in: mustSession(t, "mint")(s.Mint(t, d, repo)).
func mustSession(t testing.TB, what string) func(st int, b []byte) PublishSession {
	return func(st int, b []byte) PublishSession {
		t.Helper()
		if st/100 != 2 {
			t.Fatalf("%s: status %d: %s", what, st, b)
		}
		return ParseSession(t, b)
	}
}

// MintSession mints a session for repo with the user's cached device.
func (s *Server) MintSession(t testing.TB, user, repo string) PublishSession {
	t.Helper()
	return mustSession(t, "mint a publish session for "+user+" on "+repo)(s.Mint(t, s.deviceFor(t, user, repo), repo))
}

// PublishToken returns a new publish-session token of user for repo: the password for one
// publish (any username). The user's TOTP factor and device are set up on first use and
// cached per server (on a shared server with a setup code of repo, see deviceFor); every call
// mints a new session.
func PublishToken(t testing.TB, s *Server, user, repo string) string {
	t.Helper()
	return s.MintSession(t, user, repo).Token
}

// PublishAuth is PublishToken as Basic credentials with the user's name.
func (s *Server) PublishAuth(t testing.TB, user, repo string) Basic {
	t.Helper()
	return Basic{User: user, Pass: PublishToken(t, s, user, repo)}
}

// ManualSession asks for a manual publish session of user for repo with a UI session and a
// fresh TOTP code.
func (s *Server) ManualSession(t testing.TB, sess *Session, user, repo string) (int, []byte) {
	t.Helper()
	return s.API(t, http.MethodPost, "/api/publish/sessions/manual", map[string]string{"repo": repo}, s.TOTPProof(t, sess, user))
}

// SetupCode is the answer of POST /api/publish/setup-codes.
type SetupCode struct {
	Code      string    `json:"code"`
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expires_at"`
}

// NewSetupCode makes a setup code of user for repo the way the Publish tab does: a UI session of
// user and a fresh TOTP code.
func (s *Server) NewSetupCode(t testing.TB, user, repo string) SetupCode {
	t.Helper()
	var c SetupCode
	s.MustAPI(t, http.MethodPost, "/api/publish/setup-codes", map[string]string{"repo": repo}, s.TOTPProof(t, s.LoginTOTP(t, user), user), &c)
	if !strings.HasPrefix(c.Code, "trsu_") || c.Link != s.InternalURL+"/#/setup/"+c.Code {
		t.Fatalf("POST /api/publish/setup-codes for %s: %+v, want a trsu_ code and the link %s/#/setup/<code>", repo, c, s.InternalURL)
	}
	return c
}

// OIDCSession exchanges a CI identity token for a publish session for repo.
func (s *Server) OIDCSession(t testing.TB, token, repo string) (int, []byte) {
	t.Helper()
	return s.API(t, http.MethodPost, "/api/publish/sessions/oidc", map[string]string{"token": token, "repo": repo}, nil)
}

// CloseSession ends p with its own token and returns the status.
func (s *Server) CloseSession(t testing.TB, p PublishSession) int {
	t.Helper()
	st, _ := s.API(t, http.MethodDelete, "/api/publish/sessions/"+p.ID, nil, p.Auth())
	return st
}

// getFollowS3 GETs p as the admin and returns the body. On S3 storage the server answers 302 to
// a presigned URL on the SeaweedFS network alias; the test reads it through the host endpoint.
func getFollowS3(t *testing.T, s *Server, tg *S3Target, p string) []byte {
	t.Helper()
	if tg == nil {
		tg = s.S3
	}
	resp, body := s.Do(t, s.NewRequest(t, http.MethodGet, p, nil), s.AdminBasic())
	if resp.StatusCode == http.StatusFound && tg != nil {
		// The signature covers the Host header, so the request keeps the signed host.
		signed, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodGet, strings.Replace(signed.String(), tg.Endpoint, tg.HostEndpoint, 1), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = signed.Host
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s (presigned): %v", p, err)
		}
		defer r.Body.Close()
		if body, err = io.ReadAll(r.Body); err != nil {
			t.Fatal(err)
		}
		resp = r
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", p, resp.StatusCode, body)
	}
	return body
}
