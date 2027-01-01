package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("dockerd present without docker CLI (#1017)", func() {
	newInstaller := func(release string) (*DockerInstaller, string) {
		path := filepath.Join(GinkgoT().TempDir(), "os-release")
		Expect(os.WriteFile(path, []byte(release), 0o600)).To(Succeed())
		sbinDir := GinkgoT().TempDir()
		dockerdPath := filepath.Join(sbinDir, "dockerd")
		Expect(os.WriteFile(dockerdPath, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())

		installer := NewDockerPlugin()
		installer.osReleasePath = path
		installer.systemdRunDir = GinkgoT().TempDir()
		installer.goos = "linux"
		installer.dockerPIDFile = filepath.Join(GinkgoT().TempDir(), "docker.pid")
		installer.procRoot = GinkgoT().TempDir()
		installer.systemBinaryDirs = []string{sbinDir}
		return installer, dockerdPath
	}

	assertNoEngineOrRemove := func(calls []sdktest.Call) {
		for _, call := range calls {
			Expect(call.Args).NotTo(ContainElement("remove"))
			Expect(call.Args).NotTo(ContainElement("purge"))
			Expect(call.Args).NotTo(ContainElement("docker-ce"))
			Expect(call.Args).NotTo(ContainElement("docker.io"))
			Expect(call.Args).NotTo(ContainElement("moby-engine"))
		}
	}

	It("resolves usrmerge equivalents between /sbin and /usr/sbin", func() {
		Expect(usrmergePaths("/usr/sbin/dockerd")).To(Equal([]string{"/usr/sbin/dockerd", "/sbin/dockerd"}))
		Expect(usrmergePaths("/sbin/dockerd")).To(Equal([]string{"/sbin/dockerd", "/usr/sbin/dockerd"}))
	})

	Context("on apt family", func() {
		It("installs docker-cli with --no-remove when dockerd is owned by docker.io and decides describe steps from pid file and group", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "apt-cache", "dpkg-query", "systemctl", "id", "getent", "groupadd", "usermod")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			installer, dockerdPath := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
			recorder.Script("dpkg-query", []string{"-S", dockerdPath}, sdktest.Response{Stdout: "docker.io: " + dockerdPath + "\n"})
			recorder.Script("apt-cache", []string{"policy", "docker-cli"}, sdktest.Response{Stdout: "docker-cli:\n  Installed: (none)\n  Candidate: 26.1.5+dfsg1-1\n"})
			recorder.Script("id", []string{"-nG", "devex-test-user"}, sdktest.Response{Stdout: "devex-test-user sudo\n"})

			// Stopped daemon (no live pid file): describe plans package + service + group.
			desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionPackage, Target: "docker-cli", Scope: sdk.ScopeSystem, Detail: "installed with apt-get"},
				{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"},
				{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add devex-test-user to the group"},
			}))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())

			// Running daemon (live pid file): describe skips the service step.
			Expect(os.WriteFile(installer.dockerPIDFile, []byte("777\n"), 0o600)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(installer.procRoot, "777"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(installer.procRoot, "777", "comm"), []byte("dockerd\n"), 0o600)).To(Succeed())
			descRunning, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
			Expect(err).NotTo(HaveOccurred())
			Expect(descRunning.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionPackage, Target: "docker-cli", Scope: sdk.ScopeSystem, Detail: "installed with apt-get"},
				{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add devex-test-user to the group"},
			}))

			// Real install runs apt-get install with --no-remove (verification fails here because fake apt-get doesn't create docker on PATH).
			_, err = sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("verification failed")))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{
				Args:               []string{"install", "-y", "--no-install-recommends", "--no-remove", "docker-cli"},
				ElevationRequested: true,
			}}))
			assertNoEngineOrRemove(recorder.Calls("apt-get"))
		})

		It("installs docker-ce-cli when dockerd is owned by docker-ce", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "apt-cache", "dpkg-query", "systemctl", "id")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			installer, dockerdPath := newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n")
			recorder.Script("dpkg-query", []string{"-S", dockerdPath}, sdktest.Response{Stdout: "docker-ce:amd64: " + dockerdPath + "\n"})
			recorder.Script("apt-cache", []string{"policy", "docker-ce-cli"}, sdktest.Response{Stdout: "docker-ce-cli:\n  Installed: (none)\n  Candidate: 5:27.3.1-1~ubuntu.24.04~noble\n"})

			desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions[0]).To(Equal(sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "docker-ce-cli",
				Scope:  sdk.ScopeSystem,
				Detail: "installed with apt-get",
			}))
		})

		It("adds nothing when the stopped daemon can't be started afterwards", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "apt-cache", "dpkg-query")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			installer, dockerdPath := newInstaller("ID=debian\nVERSION_CODENAME=trixie\n")
			installer.systemdRunDir = filepath.Join(GinkgoT().TempDir(), "missing")
			recorder.Script("dpkg-query", []string{"-S", dockerdPath}, sdktest.Response{Stdout: "docker.io: " + dockerdPath + "\n"})
			recorder.Script("apt-cache", []string{"policy", "docker-cli"}, sdktest.Response{Stdout: "docker-cli:\n  Candidate: 26.1.5+dfsg1-1\n"})

			_, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("is not running; start dockerd with your service manager")))
			_, err = sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})

		DescribeTable("stops when it can't tell which docker command matches dockerd", func(owner string) {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "apt-cache", "dpkg-query", "systemctl", "id")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			installer, dockerdPath := newInstaller("ID=debian\nVERSION_CODENAME=trixie\n")
			if owner != "" {
				recorder.Script("dpkg-query", []string{"-S", dockerdPath}, sdktest.Response{Stdout: owner + ": " + dockerdPath + "\n"})
			}
			// Another engine's docker command being available doesn't make it a match.
			recorder.Script("apt-cache", []string{"policy", "docker-cli"}, sdktest.Response{Stdout: "docker-cli:\n  Candidate: 26.1.5+dfsg1-1\n"})

			_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("DevEx will not replace or remove your existing daemon")))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		},
			Entry("dockerd installed by hand", ""),
			Entry("docker-ce whose docker-ce-cli has no candidate", "docker-ce"),
			Entry("a package DevEx doesn't know", "acme-docker"),
		)

		It("stops with a specific message and does not point at devex install docker when no candidate exists", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "apt-cache", "dpkg-query", "systemctl")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			recorder.Fallback("apt-cache", sdktest.Response{Stdout: "Candidate: (none)\n"})
			installer, dockerdPath := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")

			_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(And(
				ContainSubstring(dockerdPath),
				ContainSubstring("dockerd --version"),
				ContainSubstring("https://docs.docker.com/engine/install/binaries/"),
			))
			Expect(err.Error()).NotTo(ContainSubstring("devex install docker"))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})
	})

	Context("on dnf family", func() {
		It("installs docker-cli without weak deps when moby-engine owns dockerd", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "systemctl", "id")
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			installer, dockerdPath := newInstaller("ID=fedora\n")
			recorder.Script("rpm", []string{"-qf", "--queryformat", "%{NAME}\n", dockerdPath}, sdktest.Response{Stdout: "moby-engine\n"})
			recorder.Script("dnf", []string{"-q", "repoquery", "docker-cli"}, sdktest.Response{Stdout: "docker-cli-0:26.1.3-1.fc40.x86_64\n"})

			desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions[0]).To(Equal(sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "docker-cli",
				Scope:  sdk.ScopeSystem,
				Detail: "installed with dnf",
			}))

			_, err = sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("verification failed")))
			Expect(recorder.Calls("dnf")).To(ContainElement(sdktest.Call{
				Args:               []string{"install", "-y", "--setopt=install_weak_deps=False", "docker-cli"},
				ElevationRequested: true,
			}))
			assertNoEngineOrRemove(recorder.Calls("dnf"))
		})

		It("selects docker-ce-cli for docker-ce and stops for an unowned dockerd on dnf", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "systemctl", "id")
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			recorder.Script("dnf", []string{"-q", "repoquery", "docker-ce-cli"}, sdktest.Response{Stdout: "docker-ce-cli-1:27.3.1-1.fc40.x86_64\n"})
			installer, dockerdPath := newInstaller("ID=fedora\n")

			// Unowned
			_, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("DevEx will not replace or remove your existing daemon")))

			// Owned by a package whose name only starts like one DevEx knows
			recorder.Script("rpm", []string{"-qf", "--queryformat", "%{NAME}\n", dockerdPath}, sdktest.Response{Stdout: "docker-ce-custom\n"})
			_, err = sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("DevEx will not replace or remove your existing daemon")))

			// Owned by docker-ce
			recorder.Script("rpm", []string{"-qf", "--queryformat", "%{NAME}\n", dockerdPath}, sdktest.Response{Stdout: "docker-ce\n"})
			descCE, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).NotTo(HaveOccurred())
			Expect(descCE.Actions[0].Target).To(Equal("docker-ce-cli"))
		})

		It("reports a package database that can't be read in any language", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows has no sbin directories")
			}
			sdktest.NewRecorder(GinkgoT(), "dnf", "rpm", "systemctl", "id")
			installer, _ := newInstaller("ID=fedora\n")
			// rpm answers in the user's language unless LC_ALL says otherwise.
			script := filepath.Join(GinkgoT().TempDir(), "rpm")
			Expect(os.WriteFile(script, []byte(`#!/bin/sh
if [ "$LC_ALL" = C ]; then
  echo "error: cannot open Packages database in /var/lib/rpm" >&2
else
  echo "erreur : impossible d'ouvrir la base de données Packages dans /var/lib/rpm" >&2
fi
exit 1
`), 0o755)).To(Succeed())
			GinkgoT().Setenv("LC_ALL", "fr_FR.UTF-8")
			newCommand := sdk.NewCommandContext
			DeferCleanup(func() { sdk.NewCommandContext = newCommand })
			sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				if name == "rpm" {
					return exec.CommandContext(ctx, script, args...)
				}
				return newCommand(ctx, name, args...)
			}

			_, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(MatchError(ContainSubstring("cannot open Packages database")))
		})
	})

	Context("on pacman and zypper", func() {
		DescribeTable("stops without replacing the daemon when dockerd exists without docker",
			func(release, manager string) {
				if runtime.GOOS == "windows" {
					Skip("Windows has no sbin directories")
				}
				recorder := sdktest.NewRecorder(GinkgoT(), manager, "systemctl")
				installer, dockerdPath := newInstaller(release)

				_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(And(
					ContainSubstring(dockerdPath),
					ContainSubstring("dockerd --version"),
					ContainSubstring("https://docs.docker.com/engine/install/binaries/"),
				))
				Expect(recorder.Calls(manager)).To(BeEmpty())
			},
			Entry("Arch Linux (pacman)", "ID=arch\n", "pacman"),
			Entry("openSUSE (zypper)", "ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n", "zypper"),
		)
	})
})
