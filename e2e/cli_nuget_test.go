//go:build clients

package e2e

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var cliDotnetImage = floatingImage("mcr.microsoft.com/dotnet/sdk:10.0")

// cliDotnetEnv keeps the .NET SDK quiet in the containers of the CLI tests.
var cliDotnetEnv = map[string]string{"DOTNET_CLI_TELEMETRY_OPTOUT": "1", "DOTNET_NOLOGO": "1", "DOTNET_SKIP_FIRST_TIME_EXPERIENCE": "1"}

// cliNuGetLib is a class library at /work/lib that packs as package id at version.
func cliNuGetLib(id, version string) []ContainerFile {
	return []ContainerFile{
		{Path: "/work/lib/Lib.csproj", Content: fmt.Sprintf(`<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>net10.0</TargetFramework>
    <PackageId>%s</PackageId>
    <Version>%s</Version>
    <Authors>e2e</Authors>
    <Description>A package of the CLI tests.</Description>
  </PropertyGroup>
</Project>
`, id, version)},
		{Path: "/work/lib/Hello.cs", Content: "namespace E2E;\n\npublic static class Hello\n{\n    public static string Message() => \"hello\";\n}\n"},
	}
}

func cliDotnetOpts(files []ContainerFile, env map[string]string) ClientOpts {
	all := map[string]string{}
	for k, v := range cliDotnetEnv {
		all[k] = v
	}
	for k, v := range env {
		all[k] = v
	}
	return ClientOpts{Files: files, Env: all, Timeout: 20 * time.Minute}
}

// writeStoredNupkg writes a valid .nupkg ZIP with Method=zip.Store (no deflate CPU cost) holding
// a .nuspec and a payload of payloadSize bytes.
func writeStoredNupkg(t testing.TB, id, version string, payloadSize int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), id+"."+version+".nupkg")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	nuspec := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd">
  <metadata>
    <id>%s</id>
    <version>%s</version>
    <authors>e2e</authors>
    <description>A package of the CLI tests.</description>
  </metadata>
</package>
`, id, version)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: id + ".nuspec", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(nuspec)); err != nil {
		t.Fatal(err)
	}
	if payloadSize > 0 {
		w, err = zw.CreateHeader(&zip.FileHeader{Name: "content/big.bin", Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		chunk := bytes.Repeat([]byte{0x5a}, 1<<20)
		for rem := payloadSize; rem > 0; {
			n := min(rem, int64(len(chunk)))
			if _, err := w.Write(chunk[:n]); err != nil {
				t.Fatal(err)
			}
			rem -= n
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestCLINuGet: setup and publish run dotnet pack and push the package with the session as the API
// key; publish FILE pushes pre-packed packages (large chunked + small) without a pack of its own.
func TestCLINuGet(t *testing.T) {
	t.Parallel()
	c := newCLI(t)
	OnLocalDisk(t, func(t *testing.T, opts ServerOpts) {
		s := ServerFor(t, opts)
		repo := RandName("nuget")
		s.CreateRepo(t, repo, "nuget", false, nil)
		dev := RandName("dev")
		s.CreateUser(t, dev, "dev-pass-1234")
		s.SetPerms(t, repo, dev, "repo.download", "repo.publish")
		id := "E2E.Cli" + randHex(4)
		lid := strings.ToLower(id)

		// Build the large and small pre-packed .nupkg files on the host with zip.Store so MSBuild
		// does not deflate-compress 80 MiB of random bytes, and run both publish flows in one SDK
		// container.
		bigPkg := writeStoredNupkg(t, id+".Big", "3.0.0", cliBigUpload(t))
		smallPkg := writeStoredNupkg(t, id, "3.0.0", 0)
		files := append(cliNuGetLib(id, "1.0.0"),
			ContainerFile{HostPath: bigPkg, Path: "/tmp/pkgs/" + id + ".Big.3.0.0.nupkg"},
			ContainerFile{HostPath: smallPkg, Path: "/tmp/pkgs/" + id + ".3.0.0.nupkg"},
		)
		out := c.mustRun(t, cliDotnetImage, "telesphorepo publish of .NET packages", fmt.Sprintf(`set -e
cd /work/lib
echo '=== project ==='
telesphorepo setup "$E2E_LINK"
telesphorepo publish
echo '=== files ==='
telesphorepo publish /tmp/pkgs/%[1]s.Big.3.0.0.nupkg /tmp/pkgs/%[1]s.3.0.0.nupkg
echo '=== end ==='
`, id), cliDotnetOpts(files, map[string]string{"E2E_LINK": s.NewSetupCode(t, dev, repo).Link}))

		wantText(t, "telesphorepo publish of a .NET project", section(out, "project"), "dotnet pack", "Pushed "+id+".1.0.0.nupkg")
		requireAssets(t, s, repo, "v3-flatcontainer/"+lid+"/",
			"v3-flatcontainer/"+lid+"/1.0.0/"+lid+".1.0.0.nupkg", "v3-flatcontainer/"+lid+"/1.0.0/"+lid+".nuspec")

		what := "telesphorepo publish of a large and a small package"
		filesOut := section(out, "files")
		bigLine, smallLine := "Pushed "+id+".Big.3.0.0.nupkg", "Pushed "+id+".3.0.0.nupkg"
		wantText(t, what, filesOut, "Uploading /tmp/pkgs/"+id+".Big.3.0.0.nupkg", "in chunks of", bigLine, smallLine)
		if strings.Index(filesOut, bigLine) > strings.Index(filesOut, smallLine) {
			t.Fatalf("%s: the lines are not in the order of the arguments:\n%s", what, filesOut)
		}
		wantNoText(t, what, filesOut, "dotnet pack")
		requireAssets(t, s, repo, "v3-flatcontainer/"+lid+".big/", "v3-flatcontainer/"+lid+".big/3.0.0/"+lid+".big.3.0.0.nupkg",
			"v3-flatcontainer/"+lid+".big/3.0.0/"+lid+".big.nuspec")
	})
}
