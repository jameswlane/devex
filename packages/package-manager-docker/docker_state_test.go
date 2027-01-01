package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Docker state reporting", func() {
	const socketDenied = "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock\n"

	newInstaller := func(release string) *DockerInstaller {
		installer := NewDockerPlugin()
		if release != "" {
			path := filepath.Join(GinkgoT().TempDir(), "os-release")
			Expect(os.WriteFile(path, []byte(release), 0o600)).To(Succeed())
			installer.osReleasePath = path
		} else {
			installer.osReleasePath = filepath.Join(GinkgoT().TempDir(), "missing-os-release")
		}
		installer.systemdRunDir = GinkgoT().TempDir()
		installer.goos = "linux"
		installer.dockerPIDFile = filepath.Join(GinkgoT().TempDir(), "docker.pid")
		installer.procRoot = GinkgoT().TempDir()
		installer.systemBinaryDirs = []string{}
		return installer
	}

	writeLivePID := func(installer *DockerInstaller, pid string) {
		Expect(os.WriteFile(installer.dockerPIDFile, []byte(pid+"\n"), 0o600)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(installer.procRoot, pid), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(installer.procRoot, pid, "comm"), []byte("dockerd\n"), 0o600)).To(Succeed())
	}

	DescribeTable("classifies all five states and drives describe, ensure-installed, is-installed, and status",
		func(setup func(installer *DockerInstaller) *sdktest.Recorder, wantState dockerState, wantInstalled sdk.ResultStatus, checkDescribe func(*DockerInstaller, *sdktest.Recorder), checkEnsure func(*DockerInstaller, *sdktest.Recorder), checkStatus func(*DockerInstaller, *sdktest.Recorder)) {
			installer := newInstaller("ID=arch\n")
			recorder := setup(installer)

			st, err := installer.dockerStatus(context.Background(), false)
			Expect(err).NotTo(HaveOccurred())
			Expect(st.State).To(Equal(wantState))

			isInstResp, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest(sdk.CommandIsInstalled).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(isInstResp.Results).To(Equal([]sdk.Result{{Item: "docker", Status: wantInstalled}}))

			checkStatus(installer, recorder)
			checkDescribe(installer, recorder)
			checkEnsure(installer, recorder)
		},
		Entry("absent: neither docker nor dockerd",
			func(_ *DockerInstaller) *sdktest.Recorder {
				return sdktest.NewRecorder(GinkgoT(), "pacman", "systemctl", "getent", "groupadd", "usermod", "id")
			},
			dockerStateAbsent,
			sdk.StatusNotInstalled,
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
				Expect(err).NotTo(HaveOccurred())
				Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
					{Kind: sdk.ActionPackage, Target: "docker docker-buildx docker-compose", Scope: sdk.ScopeSystem, Detail: "installed with pacman"},
					{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"},
				}))
			},
			func(installer *DockerInstaller, recorder *sdktest.Recorder) {
				// Fresh install attempts pacman + systemctl; fails verification because docker isn't on fake PATH.
				_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
				Expect(err).To(MatchError(ContainSubstring("verification failed")))
				Expect(recorder.Calls("pacman")).NotTo(BeEmpty())
				Expect(recorder.Calls("systemctl")).NotTo(BeEmpty())
			},
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
				Expect(err).To(MatchError("docker is not installed on this system"))
			},
		),
		Entry("partly installed: docker CLI without dockerd",
			func(_ *DockerInstaller) *sdktest.Recorder {
				rec := sdktest.NewRecorder(GinkgoT(), "docker", "pacman", "systemctl", "getent", "groupadd", "usermod", "id")
				rec.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
				return rec
			},
			dockerStatePartlyInstalled,
			sdk.StatusNotInstalled,
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
				Expect(err).NotTo(HaveOccurred())
				Expect(desc.Actions[0].Kind).To(Equal(sdk.ActionPackage))
			},
			func(installer *DockerInstaller, recorder *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("pacman")).NotTo(BeEmpty())
			},
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
				Expect(err).To(MatchError(And(ContainSubstring("partly installed"), ContainSubstring("dockerd"))))
			},
		),
		Entry("stopped: docker and dockerd exist but daemon is down",
			func(installer *DockerInstaller) *sdktest.Recorder {
				rec := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "pacman", "systemctl", "getent", "groupadd", "usermod", "id")
				rec.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
				rec.Script("id", []string{"-nG", "devex-test-user"}, sdktest.Response{Stdout: "devex-test-user docker\n"})
				installer.waitForDaemon = func(context.Context) bool { return true }
				return rec
			},
			dockerStateStopped,
			sdk.StatusInstalled,
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
				Expect(err).NotTo(HaveOccurred())
				Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
					{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"},
				}))
			},
			func(installer *DockerInstaller, recorder *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("pacman")).To(BeEmpty())
				Expect(recorder.Calls("systemctl")).To(Equal([]sdktest.Call{{
					Args:               []string{"enable", "--now", "docker.service"},
					ElevationRequested: true,
				}}))
			},
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
				Expect(err).To(MatchError(And(ContainSubstring("docker daemon is not running"), ContainSubstring("systemctl"))))
			},
		),
		Entry("no access: daemon running, user outside docker group",
			func(installer *DockerInstaller) *sdktest.Recorder {
				if runtime.GOOS == "windows" {
					Skip("sudo fallback is not supported on Windows")
				}
				rec := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "pacman", "systemctl", "getent", "groupadd", "usermod", "id")
				rec.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
				scriptDockerEndpoint(rec, defaultDockerSocket)
				rec.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 0})
				writeLivePID(installer, "5150")
				return rec
			},
			dockerStateNoAccess,
			sdk.StatusInstalled,
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
				Expect(err).NotTo(HaveOccurred())
				Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
					{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add devex-test-user to the group"},
				}))
			},
			func(installer *DockerInstaller, recorder *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(true))
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("systemctl")).To(BeEmpty())
				Expect(recorder.Calls("usermod")).To(Equal([]sdktest.Call{{
					Args:               []string{"-aG", "docker", "devex-test-user"},
					ElevationRequested: true,
				}}))
			},
			func(installer *DockerInstaller, recorder *sdktest.Recorder) {
				_, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("docker")).To(ContainElement(sdktest.Call{
					Args:               elevatedArgs("version"),
					ElevationRequested: true,
				}))
			},
		),
		Entry("ready: docker info succeeds (even without local dockerd, e.g. Docker Desktop or remote)",
			func(_ *DockerInstaller) *sdktest.Recorder {
				return sdktest.NewRecorder(GinkgoT(), "docker", "pacman", "systemctl", "getent", "groupadd", "usermod", "id")
			},
			dockerStateReady,
			sdk.StatusInstalled,
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
				Expect(err).NotTo(HaveOccurred())
				Expect(desc.AlreadySatisfied).To(BeTrue())
				Expect(desc.Actions).To(BeEmpty())
			},
			func(installer *DockerInstaller, recorder *sdktest.Recorder) {
				resp, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(true))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "docker-engine", Status: sdk.StatusAlreadyInstalled}}))
				Expect(recorder.Calls("systemctl")).To(BeEmpty())
				Expect(recorder.Calls("usermod")).To(BeEmpty())
			},
			func(installer *DockerInstaller, _ *sdktest.Recorder) {
				resp, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "docker", Status: sdk.StatusInstalled}}))
			},
		),
	)

	It("is satisfied once the user is in the docker group, even before they log in again", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "id", "getent", "groupadd", "usermod")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
		scriptDockerEndpoint(recorder, defaultDockerSocket)
		recorder.Script("id", []string{"-nG", "devex-test-user"}, sdktest.Response{Stdout: "devex-test-user docker\n"})
		installer := newInstaller("ID=arch\n")
		writeLivePID(installer, "5150")

		desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeTrue())
		Expect(desc.Notes).To(ContainElement(ContainSubstring("Log out and back in")))
		Expect(recorder.Calls("usermod")).To(BeEmpty())
	})

	It("doesn't take a process that reused dockerd's pid for a running daemon", func() {
		installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
		writeLivePID(installer, "4321")
		Expect(installer.dockerdPIDAlive()).To(BeTrue())
		Expect(os.WriteFile(filepath.Join(installer.procRoot, "4321", "comm"), []byte("bash\n"), 0o600)).To(Succeed())
		Expect(installer.dockerdPIDAlive()).To(BeFalse())
	})

	It("isn't satisfied by a stopped daemon it has no way to start", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "id")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
		recorder.Script("id", []string{"-nG", "devex-test-user"}, sdktest.Response{Stdout: "devex-test-user docker\n"})
		installer := newInstaller("ID=arch\n")
		installer.systemdRunDir = filepath.Join(GinkgoT().TempDir(), "missing")

		_, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
		Expect(err).To(MatchError(And(ContainSubstring("daemon is not running"), ContainSubstring("start dockerd with your service manager"))))
	})

	Context("stale socket on a stopped daemon", func() {
		It("treats permission denied with a dead pid file as stopped and plans starting the service in describe", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "dpkg-query", "systemctl", "id", "getent", "groupadd", "usermod")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("id", []string{"-nG", "devex-test-user"}, sdktest.Response{Stdout: "devex-test-user sudo\n"})

			installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
			// Write a stale pid file pointing to a PID that does not exist in procRoot.
			Expect(os.WriteFile(installer.dockerPIDFile, []byte("99999\n"), 0o600)).To(Succeed())

			st, err := installer.dockerStatus(context.Background(), false)
			Expect(err).NotTo(HaveOccurred())
			Expect(st.State).To(Equal(dockerStateStopped))

			desc, err := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(true))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"},
				{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add devex-test-user to the group"},
			}))
			for _, call := range recorder.Calls("docker") {
				Expect(call.ElevationRequested).To(BeFalse())
			}
		})

		It("confirms via sudo when elevate is true and reports stopped if sudo docker info cannot connect", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "dpkg-query")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

			installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
			st, err := installer.dockerStatus(context.Background(), true)
			Expect(err).NotTo(HaveOccurred())
			Expect(st.State).To(Equal(dockerStateStopped))
		})

		It("falls back to the pid file when sudo itself cannot run", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "dpkg-query")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})

			installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
			stDead, err := installer.dockerStatus(context.Background(), true)
			Expect(err).NotTo(HaveOccurred())
			Expect(stDead.State).To(Equal(dockerStateStopped))

			writeLivePID(installer, "4321")
			stLive, err := installer.dockerStatus(context.Background(), true)
			Expect(err).NotTo(HaveOccurred())
			Expect(stLive.State).To(Equal(dockerStateNoAccess))
		})
	})

	It("reports not_installed for is-installed (no items) and names what is missing in status on a CLI-only host without os-release", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

		installer := newInstaller("")
		resp, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest(sdk.CommandIsInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "docker", Status: sdk.StatusNotInstalled}}))

		_, err = sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("dockerd"))
	})

	It("reports a stopped daemon, not a partial install, on macOS where dockerd never runs on the host", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

		installer := newInstaller("")
		installer.goos = "darwin"
		resp, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest(sdk.CommandIsInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "docker", Status: sdk.StatusInstalled}}))

		_, err = sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest("status").Build())
		Expect(err).To(MatchError(And(ContainSubstring("not running"), ContainSubstring("Docker Desktop"))))

		_, err = sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
		Expect(err).To(MatchError(And(ContainSubstring("not running"), ContainSubstring("Docker Desktop"))))
	})

	DescribeTable("checks the Desktop engine before container inspection", func(goos string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
		installer := newInstaller("")
		installer.goos = goos
		req := sdktest.NewRequest(sdk.CommandInstall).Item(DockerItem{Image: "redis", Name: "cache"}).Build()
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), installer, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("docker")).To(BeEmpty())
		req.Options.DryRun = false
		_, err = sdktest.RunProvider(context.Background(), installer, req)
		Expect(err).To(MatchError("docker daemon is not running; " + installer.startDaemonHint()))
		Expect(recorder.Calls("docker")).To(HaveLen(1))
		Expect(recorder.Calls("docker")[0].Args).To(Equal([]string{"info"}))
	}, Entry("macOS", "darwin"), Entry("Windows", "windows"))

	It("never installs Docker Engine on a Desktop host", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		installer := newInstaller("")
		installer.goos = "windows"
		_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
		Expect(err).To(MatchError(ContainSubstring("devex install docker")))
	})

	It("stops ensure-installed without changing anything when docker-ce is half-configured", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd", "apt-get", "dpkg-query", "systemctl")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
		recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "docker-ce"}, sdktest.Response{Stdout: "half-configured"})

		installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")
		st, err := installer.dockerStatus(context.Background(), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(st.State).To(Equal(dockerStatePartlyInstalled))
		Expect(st.Detail).To(Equal("docker-ce is half-configured"))

		isInstResp, err := sdktest.RunProvider(context.Background(), installer, sdktest.NewRequest(sdk.CommandIsInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(isInstResp.Results).To(Equal([]sdk.Result{{Item: "docker", Status: sdk.StatusNotInstalled}}))

		_, err = sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(And(
			ContainSubstring("docker-ce"),
			ContainSubstring("half-configured"),
			ContainSubstring("sudo dpkg --configure -a"),
		))
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("systemctl")).To(BeEmpty())
	})
})
