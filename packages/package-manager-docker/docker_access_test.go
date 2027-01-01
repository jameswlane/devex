package main

import (
	"context"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Docker socket access", func() {
	const socketDenied = "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock\n"

	var recorder *sdktest.Recorder

	installReq := func() sdk.Request {
		detach := true
		return sdktest.NewRequest(sdk.CommandInstall).
			Item(DockerItem{Image: "postgres:16", Name: "devex-postgres", Detach: &detach}).
			Build()
	}

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "docker")
		inspect := []string{"container", "inspect", "--format", containerInspectFormat, "devex-postgres"}
		for _, args := range [][]string{inspect, elevatedArgs(inspect...)} {
			recorder.Script("docker", args, sdktest.Response{
				ExitCode: 1,
				Stderr:   "Error: No such container: devex-postgres\n",
			})
		}
	})

	Context("when the user isn't in the docker group in this session", func() {
		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
		})

		It("starts the container through sudo", func() {
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{})
			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), installReq())
			Expect(err).To(Succeed())

			Expect(recorder.Calls("docker")).To(Equal([]sdktest.Call{
				{Args: []string{"info"}},
				{Args: dockerEndpointArgs()},
				{Args: elevatedArgs("container", "inspect", "--format", containerInspectFormat, "devex-postgres"), ElevationRequested: true},
				{Args: elevatedArgs("run", "-d", "--name", "devex-postgres", "postgres:16"), ElevationRequested: true},
			}))
		})

		It("probes the socket once for every docker command in the run", func() {
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{})
			req := sdktest.NewRequest(sdk.CommandUninstall).Item(DockerItem{Container: "devex-postgres"}).Build()
			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), req)
			Expect(err).To(Succeed())

			calls := recorder.Calls("docker")
			Expect(calls).To(HaveLen(4))
			Expect(calls[0]).To(Equal(sdktest.Call{Args: []string{"info"}}))
			Expect(calls[1]).To(Equal(sdktest.Call{Args: dockerEndpointArgs()}))
			Expect(calls[2].ElevationRequested).To(BeTrue())
			Expect(calls[3].ElevationRequested).To(BeTrue())
		})

		It("accepts an engine on a Mac that only sudo reaches", func() {
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{})
			plugin := NewDockerPlugin()
			plugin.goos = "darwin"
			_, err := sdktest.RunProvider(context.Background(), plugin, ensureInstalledReq(false))
			Expect(err).To(Succeed())
			_, err = sdktest.RunProvider(context.Background(), plugin, installReq())
			Expect(err).To(Succeed())
		})

		It("tells the user to log in again when sudo can't run docker", func() {
			recorder.Script("docker", elevatedArgs("info"), sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			recorder.Script("docker", elevatedArgs(runDockerArgs()...), sdktest.Response{ExitCode: 1})

			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), installReq())

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("log out and back in"))
		})
	})

	Context("when only standalone docker-compose is installed", func() {
		It("falls back to it through sudo", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder = sdktest.NewRecorder(GinkgoT(), "docker", "docker-compose")
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("docker", []string{"compose", "version"}, sdktest.Response{ExitCode: 1, Stderr: "docker: 'compose' is not a docker command.\n"})

			req := sdktest.NewRequest("compose").Item(DockerItem{Subcommand: []string{"up"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), req)
			Expect(err).To(Succeed())

			Expect(recorder.Calls("docker-compose")).To(Equal([]sdktest.Call{{Args: elevatedArgs("up"), ElevationRequested: true}}))
			Expect(recorder.Calls("docker")).To(ContainElement(sdktest.Call{Args: []string{"compose", "version"}}))
		})
	})

	Context("when Docker is already running but only sudo reaches it", func() {
		It("still adds the user to the docker group for --add-user", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder = sdktest.NewRecorder(GinkgoT(), "docker", "usermod", "getent")
			plugin := NewDockerPlugin()
			needs := true
			plugin.dockerSudo = &needs

			Expect(plugin.addUserIfSocketDenied(context.Background(), sdk.NewChanges(false), true)).To(Succeed())

			Expect(recorder.Calls("usermod")).To(Equal([]sdktest.Call{{Args: []string{"-aG", "docker", "devex-test-user"}, ElevationRequested: true}}))
		})
	})

	Context("when docker fails with another permission error", func() {
		It("runs docker without sudo", func() {
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "WARNING: Error loading config file: open /home/u/.docker/config.json: permission denied\n"})

			Expect(NewDockerPlugin().dockerNeedsSudo(context.Background())).To(BeFalse())
		})
	})

	Context("when status can't reach the socket even with sudo", func() {
		It("reports the re-login hint instead of a stopped daemon", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock\n"})
			recorder.Script("docker", elevatedArgs("info"), sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)

			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), sdktest.NewRequest("status").Build())

			Expect(err).To(MatchError(ContainSubstring("log out and back in")))
			Expect(err.Error()).NotTo(ContainSubstring("daemon is not running"))
		})
	})

	Context("when the user can reach the Docker socket", func() {
		It("runs docker without sudo", func() {
			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), installReq())
			Expect(err).To(Succeed())

			Expect(recorder.Calls("docker")).To(Equal([]sdktest.Call{
				{Args: []string{"info"}},
				{Args: []string{"container", "inspect", "--format", containerInspectFormat, "devex-postgres"}},
				{Args: []string{"run", "-d", "--name", "devex-postgres", "postgres:16"}},
			}))
		})
	})

	Context("when the Docker daemon isn't running yet", func() {
		It("doesn't cache the probe, so a later permission error still elevates", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon. Is the docker daemon running?\n"})
			plugin := NewDockerPlugin()
			Expect(plugin.dockerNeedsSudo(context.Background())).To(BeFalse())

			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			Expect(plugin.dockerNeedsSudo(context.Background())).To(BeTrue())
		})
	})
})

func runDockerArgs() []string {
	return []string{"run", "-d", "--name", "devex-postgres", "postgres:16"}
}
