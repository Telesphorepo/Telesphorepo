//go:build e2e || clients

package e2e

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Images only used by the core and clients zones (never import), registered here so the import
// zone does not pull them.
var (
	helmImage   = floatingImage("docker.io/alpine/helm:latest")
	dindImage   = floatingImage("docker.io/library/docker:dind")
	bunImage    = floatingImage("docker.io/oven/bun:latest")
	pythonImage = floatingImage("docker.io/library/python:3-slim")
)

// ---------------------------------------------------------------- Docker in Docker

// Dind is a running Docker engine with its CLI, on TestNetwork.
type Dind struct {
	c     testcontainers.Container
	Alias string
}

var sharedDind struct {
	once sync.Once
	d    *Dind
	err  error
}

// SharedDind returns a run-wide Docker-in-Docker daemon configured with --insecure-registry=0.0.0.0/0
// so parallel tests can push/pull against any server on TestNetwork without booting separate
// privileged daemons. Callers must use unique image/container/dir names and DOCKER_CONFIG paths
// (see DockerConfig) so parallel docker logins never collide.
func SharedDind(t testing.TB) *Dind {
	t.Helper()
	sharedDind.once.Do(func() {
		alias := RandName("dind-shared")
		c, err := runLimited(context.Background(), dindImage,
			e2eContainer,
			testcontainers.WithEnv(map[string]string{"DOCKER_TLS_CERTDIR": ""}),
			testcontainers.WithCmd("--insecure-registry=0.0.0.0/0"),
			testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) { hc.Privileged = true }),
			network.WithNetwork([]string{alias}, TestNetwork),
			testcontainers.WithWaitStrategyAndDeadline(3*time.Minute, wait.ForExec([]string{"docker", "info"}).WithStartupTimeout(3*time.Minute)),
		)
		if err != nil {
			if c != nil {
				err = fmt.Errorf("%w\n%s", err, containerLogs(c))
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				_ = c.Terminate(ctx, testcontainers.StopTimeout(0))
				cancel()
			}
			sharedDind.err = err
			return
		}
		sharedDind.d = &Dind{c: c, Alias: alias}
		onRunEnd(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			_ = c.Terminate(ctx, testcontainers.StopTimeout(0))
			cancel()
		})
	})
	if sharedDind.err != nil {
		t.Fatalf("start shared docker in docker: %v", sharedDind.err)
	}
	return sharedDind.d
}

// DockerConfig returns shell lines that point DOCKER_CONFIG at a fresh temporary folder removed on
// exit, so parallel tests on SharedDind never overwrite each other's docker login credentials.
func DockerConfig() string {
	dir := "/tmp/" + RandName("dcfg")
	return fmt.Sprintf("export DOCKER_CONFIG=%[1]s\nmkdir -p %[1]s\ntrap 'rm -rf %[1]s' EXIT\n", dir)
}

// StartDind starts a Docker engine that reaches the registries insecure ("host:port") over plain
// HTTP, and waits until "docker info" answers.
func StartDind(t testing.TB, insecure ...string) *Dind {
	t.Helper()
	var args []string
	for _, h := range insecure {
		args = append(args, "--insecure-registry="+h)
	}
	return startDind(t, nil, args...)
}

// StartDindArgs starts a Docker engine with the dockerd flags args and waits until "docker info"
// answers.
func StartDindArgs(t testing.TB, args ...string) *Dind {
	t.Helper()
	return startDind(t, nil, args...)
}

// StartDindFile is StartDind with the local file src at dst in the container, copied in before
// the engine starts: Podman 6.1.4's API panics (pgzip, in joinMountAndExec) on a large copy into
// a running container, and takes every other request of the run down with it.
func StartDindFile(t testing.TB, src, dst string, mode int64, insecure ...string) *Dind {
	t.Helper()
	var args []string
	for _, h := range insecure {
		args = append(args, "--insecure-registry="+h)
	}
	return startDind(t, []testcontainers.ContainerFile{{HostFilePath: src, ContainerFilePath: dst, FileMode: mode}}, args...)
}

func startDind(t testing.TB, files []testcontainers.ContainerFile, args ...string) *Dind {
	t.Helper()
	alias := RandName("dind")
	c, err := runLimited(context.Background(), dindImage,
		e2eContainer,
		testcontainers.WithFiles(files...),
		testcontainers.WithEnv(map[string]string{"DOCKER_TLS_CERTDIR": ""}),
		testcontainers.WithCmd(args...),
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) { hc.Privileged = true }),
		network.WithNetwork([]string{alias}, TestNetwork),
		testcontainers.WithWaitStrategyAndDeadline(3*time.Minute, wait.ForExec([]string{"docker", "info"}).WithStartupTimeout(3*time.Minute)),
	)
	registerCleanup(t, c, "dind "+alias)
	if err != nil {
		t.Fatalf("start docker in docker: %v", err)
	}
	return &Dind{c: c, Alias: alias}
}

// Exec runs script with sh in the Docker engine's container and returns the exit code and the
// combined output.
func (d *Dind) Exec(t testing.TB, script string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	code, rd, err := d.c.Exec(ctx, []string{"sh", "-c", script}, tcexec.Multiplexed())
	if err != nil {
		t.Fatalf("docker in docker exec: %v", err)
	}
	out, _ := io.ReadAll(rd)
	return code, string(out)
}

// MustExec is Exec that fails the test on a non-zero exit.
func (d *Dind) MustExec(t testing.TB, what, script string) string {
	t.Helper()
	code, out := d.Exec(t, script)
	if code != 0 {
		t.Fatalf("%s: exit %d:\n%s", what, code, out)
	}
	return out
}

// DockerScratchImage returns shell commands that write a build context in the new folder dir:
// one file f<i> of sizes[i] random bytes per layer, and a Dockerfile FROM scratch that copies each
// file in its own layer. No image comes from a registry.
func DockerScratchImage(dir string, sizes ...int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "mkdir -p %[1]s && cd %[1]s\nprintf 'FROM scratch\\n' > Dockerfile\n", dir)
	for i, n := range sizes {
		fmt.Fprintf(&b, "head -c %d /dev/urandom > f%d\nprintf 'COPY f%d /f%d\\n' >> Dockerfile\n", n, i, i, i)
	}
	b.WriteString("cd /\n")
	return b.String()
}
