package main

import (
	"context"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Docker access on Windows", func() {
	const (
		unixDenied = "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock"
		pipeDenied = `error during connect: Get "http://%2F%2F.%2Fpipe%2Fdocker_engine/v1.45/info": open //./pipe/docker_engine: Access is denied.`
	)

	var recorder *sdktest.Recorder

	newWindowsPlugin := func() *DockerInstaller {
		plugin := NewDockerPlugin()
		if runtime.GOOS != "windows" {
			plugin.goos = "windows"
		}
		return plugin
	}

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "docker", "docker-compose", "usermod", "groupadd", "getent")
		recorder.Fallback("docker", sdktest.Response{ExitCode: 1, Stderr: unixDenied + "\n"})
		recorder.Fallback("docker-compose", sdktest.Response{ExitCode: 1, Stderr: unixDenied + "\n"})
		recorder.Script("docker", []string{"compose", "version"}, sdktest.Response{})
		scriptDockerEndpoint(recorder, defaultDockerSocket)
		recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{})
	})

	DescribeTable("returns docker's own error without running sudo or suggesting Linux remedies",
		func(req sdk.Request) {
			plugin := newWindowsPlugin()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)

			Expect(err).To(MatchError(And(
				ContainSubstring(unixDenied),
				Not(ContainSubstring("sudo")),
				Not(ContainSubstring("docker group")),
				Not(ContainSubstring("log out and back in")),
				Not(ContainSubstring("daemon is not running")),
			)))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
			Expect(recorder.Calls("usermod")).To(BeEmpty())
			Expect(recorder.Calls("groupadd")).To(BeEmpty())
			for _, call := range append(recorder.Calls("docker"), recorder.Calls("docker-compose")...) {
				Expect(call.ElevationRequested).To(BeFalse())
				Expect(call.Args).NotTo(Equal(dockerEndpointArgs()))
			}
		},
		Entry("status", sdktest.NewRequest("status").Build()),
		Entry("install", sdktest.NewRequest(sdk.CommandInstall).Item(DockerItem{Image: "postgres:16", Name: "devex-pg"}).Build()),
		Entry("uninstall", sdktest.NewRequest(sdk.CommandUninstall).Item(DockerItem{Container: "devex-pg"}).Build()),
		Entry("is-installed container", sdktest.NewRequest(sdk.CommandIsInstalled).Item(DockerItem{Container: "devex-pg"}).Build()),
		Entry("docker compose plugin", sdktest.NewRequest("compose").Item(DockerItem{Subcommand: []string{"up"}}).Build()),
		Entry("ensure-installed with add-user", ensureInstalledReq(true)),
	)

	DescribeTable("reports docker's own permission error in status, describe, and dry-run while is-installed still sees the CLI",
		func(stderr string) {
			recorder.Fallback("docker", sdktest.Response{ExitCode: 1, Stderr: stderr + "\n"})

			expectDenied := func(err error) {
				GinkgoHelper()
				Expect(err).To(MatchError(And(
					ContainSubstring(stderr),
					Not(ContainSubstring("sudo")),
					Not(ContainSubstring("docker group")),
					Not(ContainSubstring("log out and back in")),
					Not(ContainSubstring("daemon is not running")),
				)))
			}

			_, err := sdktest.RunProvider(context.Background(), newWindowsPlugin(), sdktest.NewRequest("status").Build())
			expectDenied(err)

			_, err = sdktest.DescribeProvider(context.Background(), newWindowsPlugin(), ensureInstalledReq(false))
			expectDenied(err)

			_, err = sdktest.RunProvider(context.Background(), newWindowsPlugin(),
				sdktest.NewRequest(sdk.CommandEnsureInstalled).DryRun(true).Build())
			expectDenied(err)

			resp, err := sdktest.RunProvider(context.Background(), newWindowsPlugin(), sdktest.NewRequest(sdk.CommandIsInstalled).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "docker", Status: sdk.StatusInstalled}}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("unix:// socket error", unixDenied),
		Entry("Windows named pipe error", pipeDenied),
	)

	DescribeTable("matches only docker permission denied errors",
		func(output string, want bool) {
			Expect(dockerSocketPermissionDenied(output)).To(Equal(want))
		},
		Entry("unix socket error", unixDenied, true),
		Entry("forward-slash docker pipe access denied", pipeDenied, true),
		Entry("backslash docker pipe access denied", `open \\.\pipe\docker_engine: Access is denied.`, true),
		Entry("dockerDesktopLinuxEngine pipe access denied", `open //./pipe/dockerDesktopLinuxEngine: Access is denied.`, true),
		Entry("unrelated file access denied", `open C:\Users\u\.docker\config.json: Access is denied.`, false),
		Entry("unrelated pipe access denied", `open //./pipe/other_service: Access is denied.`, false),
		Entry("missing docker pipe", `open //./pipe/docker_engine: The system cannot find the file specified.`, false),
	)

	It("never requests elevation for standalone docker-compose fallback on Windows", func() {
		recorder.Script("docker", []string{"compose", "version"}, sdktest.Response{ExitCode: 1, Stderr: "docker: 'compose' is not a docker command.\n"})
		plugin := newWindowsPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("compose").Item(DockerItem{Subcommand: []string{"up"}}).Build())

		Expect(err).To(MatchError(And(
			ContainSubstring(unixDenied),
			Not(ContainSubstring("sudo")),
			Not(ContainSubstring("log out and back in")),
		)))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("docker-compose")).To(Equal([]sdktest.Call{{Args: []string{"up"}}}))
	})

	It("never elevates via dockerNeedsSudo or addUserIfSocketDenied on Windows", func() {
		plugin := newWindowsPlugin()
		Expect(plugin.dockerNeedsSudo(context.Background())).To(BeFalse())
		Expect(plugin.addUserIfSocketDenied(context.Background(), sdk.NewChanges(false), true)).To(Succeed())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("usermod")).To(BeEmpty())
		Expect(recorder.Calls("groupadd")).To(BeEmpty())
	})

	It("refuses sudo in execCaptured and skips unix socket inspection on native Windows", func() {
		if runtime.GOOS != "windows" {
			Skip("native Windows guard")
		}
		_, _, err := execCaptured(context.Background(), true, "docker", "info")
		Expect(err).To(MatchError("sudo is not supported on Windows"))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("docker")).To(BeEmpty())

		host, ok := selectedDockerSocket(context.Background())
		Expect(ok).To(BeFalse())
		Expect(host).To(BeEmpty())
		Expect(recorder.Calls("docker")).To(BeEmpty())
	})
})
