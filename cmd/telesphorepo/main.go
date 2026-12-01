// Command telesphorepo is the Telesphorepo CLI. It sets up a project once from a line that the
// Publish tab of a repository gives ("telesphorepo setup LINK"), and then publishes it with the
// standard publish command of its ecosystem ("telesphorepo publish"), from a computer with a
// device key and from CI with the identity token of the job. Under the name
// docker-credential-telesphorepo it is the Docker credential helper.
//
// The CLI imports no server package. It talks to the server only through its HTTP API.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// version is stamped at build time: go build -ldflags "-X main.version=v1.2.3".
var version = "dev"

const overview = `telesphorepo publishes your project to a Telesphorepo server.

Set up a project once, with the line from the Publish tab of the repository:
  curl -fsSL https://repo.example.com/install.sh | sh -s -- setup 'https://repo.example.com/#/setup/trsu_...'

Then publish, in the project folder:
  telesphorepo publish
  telesphorepo publish dist/app.zip        (raw, Debian, Arch, RPM and NuGet repositories)

Commands:
  setup LINK          set up the project of this folder from a setup line
  publish [FILE...]   publish the project of this folder, or upload FILEs
  get URL...          download files, from private repositories too
  login [SERVER]      approve this computer as a device of SERVER, or switch accounts
  logout [SERVER]     revoke the device of the active account and remove its files
  status              show the accounts of this computer and the project of this folder
  update [SERVER]     install the CLI of the server
  version             print the version
  help [command]      show the help of a command

Run telesphorepo help <command> for examples.
`

var helps = map[string]string{
	"setup": `Set up the project of this folder from the setup line of the Publish tab:

  telesphorepo setup 'https://repo.example.com/#/setup/trsu_...'
  telesphorepo setup 'https://repo.example.com/#/setup/trsu_...' --name "build box"

A setup line works once, for 10 minutes. The CLI enrolls this computer as a device of the server
(or uses the device it has), then writes telesphorepo.toml with the server and the repository.
Commit that file: teammates and CI publish to the same repository. For a Docker repository the
CLI writes no file; it offers to add its credential helper to the Docker config file instead. On
a terminal it then offers a CI file (GitHub Actions, Jenkinsfile or a Jenkins freestyle job).
The device name defaults to the host name of the computer.
`,
	"publish": `Publish the project of this folder:

  telesphorepo publish
  telesphorepo publish dist/app.zip build/app.tar.gz   (a raw repository)
  telesphorepo publish build/hello_1.0_amd64.deb       (a Debian repository)
  telesphorepo publish hello-1.0-1-x86_64.pkg.tar.zst  (an Arch repository)
  telesphorepo publish hello-1.0-1.x86_64.rpm          (an RPM repository)
  telesphorepo publish bin/Release/Acme.Lib.1.0.0.nupkg (a NuGet repository)
  telesphorepo publish dist/app-1.0-py3-none-any.whl   (a PyPI repository, without a build)

The CLI finds telesphorepo.toml in this folder or a folder above it, mints a publish session for
its repository, and runs the publish command of the project with the token in the env:
  Maven    mvn deploy (or ./mvnw), with a temp settings file and the repository as the target
  Gradle   gradle publish (or ./gradlew), with an init script for projects with maven-publish
  Helm     helm package, then helm push to the registry
  Cargo    cargo publish, with the index of the repository and the token in the env
  npm      npm publish, or pnpm publish, yarn npm publish or bun publish by the lockfile, with the
           repository as the registry
  raw      uploads each FILE into the folder "path" of telesphorepo.toml, or the files of --tree DIR
  Debian   uploads each .deb to "dist" and "component" of telesphorepo.toml
  Arch     uploads each .pkg.tar.zst; the server reads its name, version and architecture
  RPM      uploads each .rpm; the server reads its name, version and architecture, and signs it
  .NET     dotnet pack -c Release, then pushes each package; with FILEs it pushes those .nupkg
  Python   poetry build ([tool.poetry]), uv build (uv.lock) or python -m build, then uploads
           each wheel and sdist
A Docker repository publishes with docker push and the credential helper.

A raw publish takes four flags:
  telesphorepo publish --into builds/42 app.jar                 (this folder in place of "path")
  telesphorepo publish --if-new --into builds/42 app.jar        (only when the path holds no file)
  telesphorepo publish --if-match 3f2a...c9 --into v1 latest.json (only over the file of this ETag)
  telesphorepo publish --tree out                               (each file of out at its path in it)
--if-match takes the ETag of a GET of the file (its SHA-256, with or without quotes or W/), or * for
any file, and one FILE. When the server holds another file than the flag says, the CLI stores
nothing, names the ETag of the file now and exits with code 3: read the file again and publish
again.
--tree DIR publishes every file under DIR, in subfolders too, at its path inside DIR under "path"
(or --into): out/api/v1/latest.json goes to <path>/api/v1/latest.json. It needs one publish
session, and the server stores the files in one commit: all of them, or none when it refuses one,
such as a file the repository may not overwrite. It takes no FILE, --if-new or --if-match.

Rules in telesphorepo.toml pick the repository by version. The first rule whose version glob
matches (* is any run of characters) overrides repo, path, dist or component:
  [[when]]
  version = "*-SNAPSHOT"
  repo = "snapshots"
The version is --version VERSION, else that of each FILE (.deb, .rpm, .pkg.tar.*, .nupkg, .whl;
not the files of --tree), else that of the project: Gradle and Maven ask the build; npm, Cargo,
Python, Helm and .NET read package.json, Cargo.toml, pyproject.toml, Chart.yaml and <Version> of
the project file. FILEs of several repositories publish with a session for each.

In CI the CLI mints the session with the identity token of the job: GitHub Actions (the job
needs permissions: id-token: write) or OIDC_TOKEN (Jenkins). On a computer without a device of
the server, it first asks a person to approve the computer in the browser.
`,
	"get": `Download files into this folder, as the web UI links them:

  telesphorepo get https://repo.example.com/raw/releases/app/1.0/app.tar.gz
  telesphorepo get https://repo.example.com/raw/releases/a.zip https://repo.example.com/raw/releases/b.zip
  telesphorepo get -o app.tar.gz https://repo.example.com/raw/releases/app/latest.tar.gz
  telesphorepo get -o - https://repo.example.com/raw/releases/app/SHA256SUMS | sha256sum -c

Each file goes into this folder under the last part of its URL, over a file of that name; -o
FILE names the file of one URL, and - writes it to stdout. A file is written only when the whole
download arrived. On a computer that is a device of the server (telesphorepo login), the CLI reads
as the active account, so private repositories work with no token to copy. Any other URL is read
anonymously; a file that is not public then says to run telesphorepo login first.
`,
	"login": `Approve this computer as a device of a server, or switch the account it uses:

  telesphorepo login https://repo.example.com
  telesphorepo login https://repo.example.com --name "build box"
  telesphorepo login                 (the server of this folder, or the one server)

The CLI prints a link and a code. Open the link, sign in and approve the code: the device
belongs to the account that approves it. The CLI saves the device key in
~/.telesphorepo/<server>/accounts/<user>/device.json (only you can read it).

One computer can hold several accounts of one server, say an administrator and a publisher. One
of them is active: publish, setup and the Docker credential helper use it. With accounts on the
server, login on a terminal lists them and asks:
  Keep alice                  the active account stays
  Switch to bob               bob becomes the active account
  Log in as another account   approve a new code; sign in to the browser as that account (the
                              approval page offers "Sign in as someone else")
Without a terminal a computer that has a device of the server keeps it.
`,
	"logout": `Log out the active account of a server: revoke its device and delete its files:

  telesphorepo logout
  telesphorepo logout https://repo.example.com

The CLI revokes the device of the active account on the server and deletes its key. When other
accounts of the server remain, one of them becomes active (on a terminal you pick it). The last
account also removes the credential helper entries of the server from the Docker config file and
deletes ~/.telesphorepo/<server>/. Without SERVER it acts on the server of the project of this
folder, else on the one server of this computer.
`,
	"status": `Show the accounts of this computer and the project of this folder:

  telesphorepo status

For each server: each account with its device and whether the server accepts it (* marks the
active one), and the credential helper entries.
For this folder: telesphorepo.toml, the command that telesphorepo publish runs and, with rules,
the version and the repository it picks. It prints no secret.
`,
	"update": `Install the CLI of the server:

  telesphorepo update
  telesphorepo update https://repo.example.com

The server of the project of this folder comes first, then SERVER, then the one server of this
computer. The CLI downloads the CLI of the server, checks its SHA-256 and replaces itself. A CLI
that is newer than the server's stays: a newer CLI works with an older server.
`,
	"version": `Print the version:

  telesphorepo version
`,
}

func main() {
	removeOld()
	prog := strings.ToLower(strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe"))
	if prog == dockerHelperName {
		os.Exit(dockerMain(os.Args[1:]))
	}
	os.Exit(run(os.Args[1:]))
}

// run runs the command of args and returns the exit code.
func run(args []string) int {
	if len(args) == 0 {
		renderHelp(os.Stderr, errp, overview)
		return 2
	}
	cmd, rest := args[0], args[1:]
	if cmd == "help" || cmd == "--help" || cmd == "-h" {
		if len(rest) > 0 && helps[rest[0]] != "" {
			renderHelp(os.Stdout, out, helps[rest[0]])
		} else {
			renderHelp(os.Stdout, out, overview)
		}
		return 0
	}
	if cmd == "version" || cmd == "--version" {
		fmt.Println("telesphorepo " + version)
		return 0
	}
	f := commands[cmd]
	if f == nil {
		failLine(os.Stderr, fmt.Sprintf("unknown command %q", cmd))
		fmt.Fprintln(os.Stderr)
		renderHelp(os.Stderr, errp, overview)
		return 2
	}
	for _, a := range rest {
		if a == "--help" || a == "-h" {
			renderHelp(os.Stdout, out, helps[cmd])
			return 0
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer drift(ctx)
	err := f(ctx, rest)
	if err == nil {
		return 0
	}
	code, again := handle(ctx, cmd, err)
	if !again {
		return code
	}
	if err := f(ctx, rest); err != nil {
		code, _ = handle(ctx, "", err)
		return code
	}
	return 0
}

// commands are the commands of the overview.
var commands = map[string]func(context.Context, []string) error{
	"setup":   setup,
	"publish": publish,
	"get":     get,
	"login":   login,
	"logout":  logout,
	"status":  status,
	"update":  updateCmd,
}

// usageError is a command with wrong arguments.
type usageError struct{ cmd string }

func (e *usageError) Error() string { return "wrong arguments for " + e.cmd }

func usage(cmd string) error { return &usageError{cmd} }

// handle reports err and returns the exit code. again is true when a remedy ran and the command
// should run once more: the device flow of the remedy login, or an update of the CLI for an
// entry of the change log. cmd is "" when the command already ran again.
func handle(ctx context.Context, cmd string, err error) (code int, again bool) {
	var ue *usageError
	var ee *exitError
	var ce *compatError
	var pe *problemError
	var che *changedError
	switch {
	case errors.As(err, &ue):
		renderHelp(os.Stderr, errp, helps[ue.cmd])
		return 2, false
	case errors.As(err, &che):
		failLine(os.Stderr, che.Error())
		return 3, false
	case errors.As(err, &ee):
		if ee.name != "" {
			failLine(os.Stderr, "telesphorepo: "+ee.Error())
		}
		return ee.code, false
	case errors.Is(err, context.Canceled):
		failLine(os.Stderr, "telesphorepo: stopped")
		return 130, false
	case errors.As(err, &ce):
		return compatStop(ctx, cmd, ce), false
	case errors.As(err, &pe):
		pe.render(os.Stderr)
		if cmd == "" || !interactive() || pe.p.Remedy == nil {
			return 1, false
		}
		switch pe.p.Remedy.Action {
		case remedyLogin:
			id, perr := parseIdentity(pe.server)
			if perr != nil {
				return 1, false
			}
			if _, err := loginDevice(ctx, newClient(id), deviceName()); err != nil {
				report(err)
				return 1, false
			}
			return 0, true
		case remedyUpdateCLI:
			id, perr := parseIdentity(pe.server)
			if perr == nil && trusted(id) && confirm("Update now?", true) {
				if err := update(ctx, id); err != nil {
					report(err)
				}
			}
		}
		return 1, false
	}
	report(err)
	return 1, false
}

// report prints an error of the CLI on stderr.
func report(err error) {
	var pe *problemError
	if errors.As(err, &pe) {
		pe.render(os.Stderr)
		return
	}
	var ce *compatError
	if errors.As(err, &ce) {
		reportCompat(err)
		return
	}
	failLine(os.Stderr, "telesphorepo: "+err.Error())
}

// reportCompat prints a compatError: the summaries of the entries, then what the person does.
func reportCompat(err error) {
	var ce *compatError
	if !errors.As(err, &ce) {
		report(err)
		return
	}
	printSummaries(ce)
	id, _ := parseIdentity(ce.server)
	if ce.cli {
		fmt.Fprintf(os.Stderr, "This needs CLI %s; you have %s. Install the CLI of the server:\n", errp.bold(ce.need), ce.running)
		codeLine(installLine(id))
		return
	}
	fmt.Fprintf(os.Stderr, "This needs server %s; the server runs %s. Ask the server admin to update.\n", errp.bold(ce.need), ce.running)
}

// printSummaries prints the summaries of the change log entries that stop the command.
func printSummaries(ce *compatError) {
	for _, s := range ce.summaries {
		fail("%s", s)
	}
}

// compatStop handles an entry of the change log that stops the command cmd. For an entry that
// needs a newer CLI, on a terminal, it offers the update and then runs the command again with the
// new binary. It returns the exit code.
func compatStop(ctx context.Context, cmd string, ce *compatError) int {
	if !ce.cli || cmd == "" || !interactive() {
		reportCompat(ce)
		return 1
	}
	printSummaries(ce)
	id, err := parseIdentity(ce.server)
	if err != nil || !trusted(id) || !confirm("Update now?", true) {
		fmt.Fprintln(os.Stderr, "Install the CLI of the server:")
		codeLine(installLine(id))
		return 1
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		report(err)
		return 1
	}
	exe = filepath.Join(filepath.Dir(exe), cliName())
	if err := update(ctx, id); err != nil {
		report(err)
		return 1
	}
	again := exec.Command(exe, os.Args[1:]...)
	again.Stdin, again.Stdout, again.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := again.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return max(ee.ExitCode(), 1)
		}
		report(err)
		return 1
	}
	return 0
}

// drift runs the drift notice for each server that the command talked to. After an update of
// the CLI it has nothing to say.
func drift(ctx context.Context) {
	if updated {
		return
	}
	seen := map[string]bool{}
	for _, cp := range compats {
		if !seen[cp.id.base()] {
			seen[cp.id.base()] = true
			cp.drift(ctx)
		}
	}
}
