package main

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func ensureInstalledReq(addUser bool) sdk.Request {
	b := sdktest.NewRequest(sdk.CommandEnsureInstalled)
	if addUser {
		b.Settings(map[string]any{"add_user": true})
	}
	return b.Build()
}

var _ = Describe("Docker Engine ensure-installed", func() {
	var recorder *sdktest.Recorder

	managers := []string{"apt-get", "install", "curl", "chmod", "dpkg", "tee", "dnf", "pacman", "zypper", "systemctl", "getent", "groupadd", "usermod", "id"}
	queryTools := []string{"dpkg-query", "rpm"}

	newInstaller := func(release string) *DockerInstaller {
		path := filepath.Join(GinkgoT().TempDir(), "os-release")
		Expect(os.WriteFile(path, []byte(release), 0o600)).To(Succeed())
		installer := NewDockerPlugin()
		installer.osReleasePath = path
		installer.systemdRunDir = GinkgoT().TempDir()
		installer.goos = "linux"
		installer.dockerPIDFile = filepath.Join(GinkgoT().TempDir(), "docker.pid")
		installer.procRoot = GinkgoT().TempDir()
		installer.systemBinaryDirs = []string{}
		return installer
	}

	expectNothingRan := func() {
		for _, command := range managers {
			if command == "dpkg" || command == "id" {
				continue
			}
			Expect(recorder.Calls(command)).To(BeEmpty(), "%s ran while describing", command)
		}
	}

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(append([]string(nil), managers...), queryTools...)...)
		recorder.Script("dpkg", []string{"--print-architecture"}, sdktest.Response{Stdout: "amd64\n"})
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
		recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
	})

	DescribeTable("fails to describe a fresh Docker Engine install on Debian/Ubuntu and points to the catalog",
		func(release string) {
			_, err := sdktest.DescribeProvider(context.Background(), newInstaller(release), ensureInstalledReq(true))
			Expect(err).To(MatchError(And(
				ContainSubstring("apt provider"),
				ContainSubstring("devex install docker"),
			)))
			expectNothingRan()
		},
		Entry("Ubuntu", "ID=ubuntu\nVERSION_CODENAME=noble\n"),
		Entry("Debian", "ID=debian\nVERSION_CODENAME=bookworm\n"),
		Entry("Ubuntu derivative", "ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nUBUNTU_CODENAME=noble\n"),
	)

	DescribeTable("describes each distribution's documented install",
		func(release, repository string, want []sdk.PlannedAction) {
			description, err := sdktest.DescribeProvider(context.Background(), newInstaller(release), ensureInstalledReq(false))
			Expect(err).NotTo(HaveOccurred())
			Expect(description.Actions).To(Equal(append(want,
				sdk.PlannedAction{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"})))
			var downloads []sdk.PlannedDownload
			if repository != "" {
				downloads = []sdk.PlannedDownload{{URL: repository}}
			}
			Expect(description.Downloads).To(Equal(downloads))
			expectNothingRan()
		},
		Entry("Fedora", "ID=fedora\n", "https://download.docker.com/linux/fedora/docker-ce.repo", []sdk.PlannedAction{
			{Kind: sdk.ActionPackage, Target: "ca-certificates curl", Scope: sdk.ScopeSystem, Detail: "installed with dnf"},
			{Kind: sdk.ActionRepository, Target: dockerRPMRepoPath, Scope: sdk.ScopeSystem, Detail: "Docker's repository from https://download.docker.com/linux/fedora/docker-ce.repo"},
			{Kind: sdk.ActionPackage, Target: "docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin", Scope: sdk.ScopeSystem, Detail: "installed with dnf"},
		}),
		Entry("RHEL derivative", "ID=rocky\nID_LIKE=\"rhel centos fedora\"\n", "https://download.docker.com/linux/rhel/docker-ce.repo", []sdk.PlannedAction{
			{Kind: sdk.ActionPackage, Target: "ca-certificates curl", Scope: sdk.ScopeSystem, Detail: "installed with dnf"},
			{Kind: sdk.ActionRepository, Target: dockerRPMRepoPath, Scope: sdk.ScopeSystem, Detail: "Docker's repository from https://download.docker.com/linux/rhel/docker-ce.repo"},
			{Kind: sdk.ActionPackage, Target: "docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin", Scope: sdk.ScopeSystem, Detail: "installed with dnf"},
		}),
		Entry("Arch Linux", "ID=arch\n", "", []sdk.PlannedAction{
			{Kind: sdk.ActionPackage, Target: "docker docker-buildx docker-compose", Scope: sdk.ScopeSystem, Detail: "installed with pacman"},
		}),
		Entry("openSUSE", "ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n", "", []sdk.PlannedAction{
			{Kind: sdk.ActionPackage, Target: "docker docker-compose", Scope: sdk.ScopeSystem, Detail: "installed with zypper"},
		}),
	)

	It("is already satisfied when Docker runs and the user reaches its socket", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "docker")...)

		description, err := sdktest.DescribeProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), ensureInstalledReq(true))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Validate()).To(Succeed())
		Expect(description.AlreadySatisfied).To(BeTrue())
		Expect(recorder.Calls("usermod")).To(BeEmpty())
	})

	It("previews starting a stopped daemon and adding a user outside the group", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "docker", "dockerd")...)
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
		recorder.Script("id", []string{"-nG", "devex-test-user"}, sdktest.Response{Stdout: "devex-test-user sudo\n"})

		description, err := sdktest.DescribeProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), ensureInstalledReq(true))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"},
			{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add devex-test-user to the group"},
		}))
		expectNothingRan()
	})

	It("installs the engine on a host with only the Docker CLI", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "docker")...)
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

		description, err := sdktest.DescribeProvider(context.Background(), newInstaller("ID=arch\n"), ensureInstalledReq(false))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions[0]).To(Equal(sdk.PlannedAction{Kind: sdk.ActionPackage, Target: "docker docker-buildx docker-compose", Scope: sdk.ScopeSystem, Detail: "installed with pacman"}))
	})

	It("starts Docker with service where systemd isn't running", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "service")...)
		installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
		installer.systemdRunDir = filepath.Join(GinkgoT().TempDir(), "missing")

		Expect(installer.startDockerService(context.Background(), sdk.NewChanges(false))).To(Succeed())
		Expect(recorder.Calls("service")).To(Equal([]sdktest.Call{{Args: []string{"docker", "start"}, ElevationRequested: true}}))
	})

	It("skips the group change for root on a fresh install", func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{Elevated: true,
				Getenv:      func(string) string { return "" },
				CurrentUser: func() (*user.User, error) { return &user.User{Uid: "0", Username: "root", HomeDir: "/root"}, nil },
				LookupUser:  user.Lookup,
			}
		}

		description, err := sdktest.DescribeProvider(context.Background(), newInstaller("ID=arch\n"), ensureInstalledReq(true))
		Expect(err).NotTo(HaveOccurred())
		for _, action := range description.Actions {
			Expect(action.Kind).NotTo(Equal(sdk.ActionGroup))
		}
	})

	It("notes that the service is left alone without systemd", func() {
		installer := newInstaller("ID=arch\n")
		installer.systemdRunDir = filepath.Join(GinkgoT().TempDir(), "missing")

		description, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(HaveLen(1))
		Expect(description.Notes).To(ConsistOf(ContainSubstring("systemd is not running")))
	})

	DescribeTable("refuses to describe other requests", func(req sdk.Request) {
		_, err := sdktest.DescribeProvider(context.Background(), NewDockerPlugin(), req)
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
	},
		Entry("another command", sdktest.NewRequest("pull").Item(DockerItem{Image: "postgres:16"}).Build()),
		Entry("an install without an image", sdktest.NewRequest(sdk.CommandInstall).Build()),
	)

	It("says that installing the engine downloads the repository, and running a container doesn't (#1540)", func() {
		installer := newInstaller("ID=fedora\n")
		description, err := sdktest.DescribeProvider(context.Background(), installer,
			sdktest.NewRequest(sdk.CommandInstall).Settings(DockerSettings{Engine: true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Downloads).To(Equal([]sdk.PlannedDownload{{URL: "https://download.docker.com/linux/fedora/docker-ce.repo"}}))

		for _, command := range []string{sdk.CommandInstall, sdk.CommandEnsureInstalled} {
			description, err = sdktest.DescribeProvider(context.Background(), installer,
				sdktest.NewRequest(command).Item(DockerItem{Image: "postgres:16", Name: "db", Env: []string{"PASSWORD=hunter2"}}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(description.Downloads).To(BeEmpty())
			Expect(description.Actions).To(Equal([]sdk.PlannedAction{{
				Kind: sdk.ActionShell, Target: "docker run postgres:16", Scope: sdk.ScopeUser,
				Detail: "start a container named db, or keep the one that exists",
			}}))
		}
		expectNothingRan()
	})

	It("installs on Fedora from Docker's repo file, which works with dnf5", func() {
		Expect(newInstaller("ID=fedora\n").installDockerEngine(context.Background(), sdk.NewChanges(false))).To(Succeed())

		Expect(recorder.Calls("curl")).To(Equal([]sdktest.Call{{
			Args: []string{"-fsSL", "https://download.docker.com/linux/fedora/docker-ce.repo", "-o", dockerRPMRepoPath}, ElevationRequested: true,
		}}))
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "-y", "ca-certificates", "curl"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}, ElevationRequested: true},
		}))
	})

	It("starts the service and adds the user, creating the group if it is missing", func() {
		recorder.Script("getent", []string{"group", "docker"}, sdktest.Response{ExitCode: 2})
		installer := newInstaller("ID=arch\n")
		changes := sdk.NewChanges(false)

		Expect(installer.startDockerService(context.Background(), changes)).To(Succeed())
		Expect(installer.addUserToDockerGroup(context.Background(), changes)).To(Succeed())

		Expect(recorder.Calls("systemctl")).To(Equal([]sdktest.Call{{Args: []string{"enable", "--now", "docker.service"}, ElevationRequested: true}}))
		Expect(recorder.Calls("groupadd")).To(Equal([]sdktest.Call{{Args: []string{"--system", "docker"}, ElevationRequested: true}}))
		Expect(recorder.Calls("usermod")).To(Equal([]sdktest.Call{{Args: []string{"-aG", "docker", "devex-test-user"}, ElevationRequested: true}}))
	})

	Describe("remove-engine", func() {
		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "dpkg-query", "rpm")...)
		})

		dpkgInstalled := func(packages ...string) {
			for _, pkg := range packages {
				recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", pkg}, sdktest.Response{Stdout: "installed"})
			}
		}

		removeEngineReq := func() sdk.Request {
			return sdktest.NewRequest("remove-engine").Build()
		}

		DescribeTable("rejects names before probing or removing Docker Engine", func(ctx SpecContext, dryRun, describe bool) {
			dpkgInstalled(dockerEnginePackages...)
			installer := newInstaller("ID=debian\n")
			req := sdktest.NewRequest("remove-engine").Item(sdk.PackagesItem{ID: "redis"}).DryRun(dryRun).Build()
			var err error
			if describe {
				_, err = sdktest.DescribeProvider(ctx, installer, req)
			} else {
				_, err = sdktest.RunProvider(ctx, installer, req)
			}
			Expect(err).To(MatchError(ContainSubstring("remove-engine takes no arguments")))
			Expect(recorder.Calls("dpkg-query")).To(BeEmpty())
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		}, Entry("execute", false, false), Entry("dry run", true, false), Entry("describe", true, true))

		DescribeTable("removes the packages ensure-installed installed",
			func(release, manager string, args []string) {
				dpkgInstalled(dockerEnginePackages...)
				_, err := sdktest.RunProvider(context.Background(), newInstaller(release), removeEngineReq())
				Expect(err).To(Succeed())
				Expect(recorder.Calls(manager)).To(ContainElement(sdktest.Call{Args: args, ElevationRequested: true}))
			},
			Entry("Debian", "ID=debian\nVERSION_CODENAME=bookworm\n", "apt-get", []string{"remove", "-y", "docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}),
			Entry("Fedora", "ID=fedora\n", "dnf", []string{"remove", "-y", "docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}),
			Entry("Arch Linux", "ID=arch\n", "pacman", []string{"-R", "--noconfirm", "docker", "docker-buildx", "docker-compose"}),
		)

		It("checks each package without elevation", func() {
			dpkgInstalled(dockerEnginePackages...)
			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("dpkg-query")).To(HaveLen(len(dockerEnginePackages)))
			for _, call := range recorder.Calls("dpkg-query") {
				Expect(call.ElevationRequested).To(BeFalse())
			}
		})

		It("removes only the packages that are installed", func() {
			dpkgInstalled("docker-ce", "docker-ce-cli", "containerd.io")
			recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "docker-compose-plugin"}, sdktest.Response{Stdout: "config-files"})

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"remove", "-y", "docker-ce", "docker-ce-cli", "containerd.io"}, ElevationRequested: true}}))
		})

		It("removes only the Arch packages that are installed", func() {
			recorder.Script("pacman", []string{"-Q", "docker-compose"}, sdktest.Response{ExitCode: 1, Stderr: "error: package 'docker-compose' was not found\n"})

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=arch\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("pacman")).To(ContainElement(sdktest.Call{Args: []string{"-R", "--noconfirm", "docker", "docker-buildx"}, ElevationRequested: true}))
		})

		DescribeTable("fails without removing anything when another Docker engine is installed",
			func(release, manager, binary string) {
				recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "dpkg-query", "rpm", binary)...)
				recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching docker-ce\n"})
				recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})

				_, err := sdktest.RunProvider(context.Background(), newInstaller(release), removeEngineReq())

				Expect(err).To(MatchError(And(ContainSubstring("dockerd is installed"), ContainSubstring("docker.io"), ContainSubstring("/var/lib/docker"))))
				Expect(recorder.Calls(manager)).To(BeEmpty())
			},
			Entry("docker.io on Ubuntu", "ID=ubuntu\nVERSION_CODENAME=noble\n", "apt-get", "dockerd"),
			Entry("moby-engine on Fedora", "ID=fedora\n", "dnf", "dockerd"),
		)

		It("fails without removing anything when docker.io sits next to DevEx's Compose plugin", func() {
			recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "dpkg-query", "docker", "dockerd")...)
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			dpkgInstalled("docker-compose-plugin")

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), removeEngineReq())

			Expect(err).To(MatchError(ContainSubstring("dockerd is installed, but docker-ce")))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})

		It("removes installed RPM packages only after querying each one", func() {
			for _, pkg := range dockerEnginePackages {
				recorder.Script("rpm", []string{"-q", "--quiet", pkg}, sdktest.Response{})
			}
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			recorder.Script("rpm", []string{"-q", "--quiet", "docker-compose-plugin"}, sdktest.Response{ExitCode: 1})

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=fedora\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"remove", "-y", "docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin"}, ElevationRequested: true}}))
		})

		It("removes a leftover docker-ce-cli once docker-ce is gone", func() {
			recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "dpkg-query", "docker")...)
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			dpkgInstalled("docker-ce-cli")

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"remove", "-y", "docker-ce-cli"}, ElevationRequested: true}}))
		})

		It("succeeds without removing anything when Docker is not installed", func() {
			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})

		DescribeTable("fails without removing anything when a package query fails",
			func(release, queryTool, manager string, exitCode int, stderr string) {
				recorder.Fallback(queryTool, sdktest.Response{ExitCode: exitCode, Stderr: stderr})

				_, err := sdktest.RunProvider(context.Background(), newInstaller(release), removeEngineReq())

				Expect(err).To(MatchError(ContainSubstring(stderr)))
				if manager == "pacman" {
					for _, call := range recorder.Calls("pacman") {
						Expect(call.Args).NotTo(ContainElement("-R"))
					}
				} else {
					Expect(recorder.Calls(manager)).To(BeEmpty())
				}
			},
			Entry("Debian dpkg-query exit 2", "ID=debian\nVERSION_CODENAME=bookworm\n", "dpkg-query", "apt-get", 2, "dpkg-query: error: parsing file '/var/lib/dpkg/status' near line 0"),
			Entry("Fedora rpm database failure", "ID=fedora\n", "rpm", "dnf", 1, "error: cannot open Packages database in /var/lib/rpm"),
			Entry("openSUSE rpm database failure", "ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n", "rpm", "zypper", 1, "error: cannot open Packages database in /var/lib/rpm"),
			Entry("Arch pacman exit 255", "ID=arch\n", "pacman", "pacman", 255, "error: failed to initialize alpm library"),
			Entry("Arch pacman exit 1 with unexpected stderr", "ID=arch\n", "pacman", "pacman", 1, "error: could not open file /var/lib/pacman/local/ALPM_DB_VERSION: Permission denied"),
			Entry("Arch pacman skipping a damaged entry", "ID=arch\n", "pacman", "pacman", 1, "error: invalid name for database entry 'docker'\nerror: package 'docker' was not found"),
		)

		It("fails without removing anything when a later package query fails", func() {
			dpkgInstalled("docker-ce")
			recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "docker-ce-cli"}, sdktest.Response{
				ExitCode: 2,
				Stderr:   "dpkg-query: error: parsing file '/var/lib/dpkg/status' near line 0\n",
			})

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n"), removeEngineReq())

			Expect(err).To(MatchError(ContainSubstring("dpkg-query: error: parsing file '/var/lib/dpkg/status' near line 0")))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})

		It("fails without removing anything when the query tool is missing", func() {
			recorder = sdktest.NewRecorder(GinkgoT(), managers...)

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=fedora\n"), removeEngineReq())

			Expect(err).To(MatchError(And(
				ContainSubstring("docker-ce"),
				ContainSubstring("rpm"),
			)))
			Expect(recorder.Calls("dnf")).To(BeEmpty())
		})

		It("reports not_installed when Fedora and Arch confirm nothing is installed, and queries pacman with LC_ALL=C", func() {
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			fedoraResp, err := sdktest.RunProvider(context.Background(), newInstaller("ID=fedora\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(fedoraResp.Results).To(Equal([]sdk.Result{{Item: "docker-engine", Status: sdk.StatusNotInstalled}}))
			Expect(recorder.Calls("dnf")).To(BeEmpty())

			for _, pkg := range dockerArchPackages {
				recorder.Script("pacman", []string{"-Q", pkg}, sdktest.Response{ExitCode: 1, Stderr: "warning: directive 'Example' in section 'options' not recognized.\nerror: package '" + pkg + "' was not found\n"})
			}
			var pacmanCmds []*exec.Cmd
			origNewCommand := sdk.NewCommandContext
			DeferCleanup(func() { sdk.NewCommandContext = origNewCommand })
			sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				cmd := origNewCommand(ctx, name, args...)
				if name == "pacman" && len(args) > 0 && args[0] == "-Q" {
					pacmanCmds = append(pacmanCmds, cmd)
				}
				return cmd
			}

			archResp, err := sdktest.RunProvider(context.Background(), newInstaller("ID=arch\n"), removeEngineReq())
			Expect(err).To(Succeed())
			Expect(archResp.Results).To(Equal([]sdk.Result{{Item: "docker-engine", Status: sdk.StatusNotInstalled}}))
			for _, call := range recorder.Calls("pacman") {
				Expect(call.Args).NotTo(ContainElement("-R"))
			}
			Expect(pacmanCmds).To(HaveLen(len(dockerArchPackages)))
			for _, cmd := range pacmanCmds {
				Expect(cmd.Env).To(ContainElement("LC_ALL=C"))
			}
		})
	})

	It("fails ensure-installed when docker.service does not start", func() {
		recorder.Script("systemctl", []string{"enable", "--now", "docker.service"}, sdktest.Response{ExitCode: 1, Stderr: "Job for docker.service failed\n"})

		_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=arch\n"), ensureInstalledReq(true))

		Expect(err).To(MatchError(ContainSubstring("failed to enable and start docker.service")))
		Expect(recorder.Calls("usermod")).To(BeEmpty())
	})

	It("fails ensure-installed when the requested group change fails", func() {
		recorder.Script("usermod", []string{"-aG", "docker", "devex-test-user"}, sdktest.Response{ExitCode: 6})

		_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=arch\n"), ensureInstalledReq(true))

		Expect(err).To(MatchError(ContainSubstring("failed to add user to docker group")))
	})

	It("never elevates while describing a daemon only sudo can reach", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(append([]string(nil), managers...), "docker", "dpkg-query")...)
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock\n"})
		scriptDockerEndpoint(recorder, defaultDockerSocket)

		installer := newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n")
		Expect(os.WriteFile(installer.dockerPIDFile, []byte("4242\n"), 0o600)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(installer.procRoot, "4242"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(installer.procRoot, "4242", "comm"), []byte("dockerd\n"), 0o600)).To(Succeed())

		description, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add devex-test-user to the group"},
		}))
		Expect(recorder.Calls("docker")).NotTo(BeEmpty())
		for _, call := range recorder.Calls("docker") {
			Expect(call.ElevationRequested).To(BeFalse())
		}
	})

	It("leaves root alone when run as root with Docker already running", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), append(managers, "docker")...)
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{Elevated: true,
				Getenv:      func(string) string { return "" },
				CurrentUser: func() (*user.User, error) { return &user.User{Uid: "0", Username: "root", HomeDir: "/root"}, nil },
				LookupUser:  user.Lookup,
			}
		}

		_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=arch\n"), ensureInstalledReq(true))
		Expect(err).To(Succeed())
		Expect(recorder.Calls("usermod")).To(BeEmpty())
	})

	DescribeTable("adds the invoking user, not root, under sudo",
		func(dockerRunning bool) {
			commands := managers
			if dockerRunning {
				commands = append(managers, "docker")
			}
			recorder = sdktest.NewRecorder(GinkgoT(), commands...)
			recorder.Script("id", []string{"-nG", "alice"}, sdktest.Response{Stdout: "alice sudo\n"})
			original := sdk.NewPrivilegeResolver
			DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{Elevated: true,
					Getenv:      func(name string) string { return map[string]string{"SUDO_USER": "alice"}[name] },
					CurrentUser: func() (*user.User, error) { return &user.User{Uid: "0", Username: "root", HomeDir: "/root"}, nil },
					LookupUser: func(string) (*user.User, error) {
						return &user.User{Uid: "1000", Username: "alice", HomeDir: "/home/alice"}, nil
					},
				}
			}
			GinkgoT().Setenv("USER", "root")

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=arch\n"), ensureInstalledReq(true))
			if !dockerRunning {
				Expect(err).To(MatchError(ContainSubstring("verification failed")))
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(recorder.Calls("usermod")).To(HaveLen(1))
			Expect(recorder.Calls("usermod")[0].Args).To(Equal([]string{"-aG", "docker", "alice"}))
		},
		Entry("on a fresh install", false),
		Entry("when Docker already runs", true),
	)
})
