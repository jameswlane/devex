package main

import (
	"context"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const defaultDockerSocket = "unix:///var/run/docker.sock"

func dockerEndpointArgs() []string {
	return []string{"context", "inspect", "--format", dockerEndpointFormat}
}

// elevatedArgs is the argv of a docker command DevEx runs through sudo.
func elevatedArgs(args ...string) []string {
	return append([]string{"--host", defaultDockerSocket}, args...)
}

// scriptDockerEndpoint makes the fake docker CLI report host as the endpoint
// this session selected.
func scriptDockerEndpoint(recorder *sdktest.Recorder, host string) {
	recorder.Script("docker", dockerEndpointArgs(), sdktest.Response{Stdout: host + "\n"})
}

// On sudo's side DOCKER_HOST, DOCKER_CONTEXT and the user's current context are
// gone, so every elevated command must name the daemon itself (#1424).
var _ = Describe("Docker daemon selected by DOCKER_HOST or a context", func() {
	const otherSocket = "unix:///var/tmp/other.sock"

	var recorder *sdktest.Recorder

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "docker", "docker-compose")
	})

	Context("when only root can open the selected socket", func() {
		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "permission denied while trying to connect to the docker API at " + otherSocket + "\n"})
			scriptDockerEndpoint(recorder, otherSocket)
			recorder.Script("sudo", []string{"--", "docker", "--host", otherSocket, "info"}, sdktest.Response{})
		})

		elevated := func(args ...string) sdktest.Call {
			return sdktest.Call{Args: append([]string{"--host", otherSocket}, args...), ElevationRequested: true}
		}
		run := func(req sdk.Request) []sdktest.Call {
			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			var calls []sdktest.Call
			for _, call := range append(recorder.Calls("docker"), recorder.Calls("docker-compose")...) {
				if call.ElevationRequested {
					calls = append(calls, call)
				}
			}
			return calls
		}

		It("creates the container there", func() {
			inspect := []string{"container", "inspect", "--format", containerInspectFormat, "devex-h"}
			recorder.Script("docker", append([]string{"--host", otherSocket}, inspect...), sdktest.Response{ExitCode: 1, Stderr: "Error: No such container: devex-h\n"})
			req := sdktest.NewRequest(sdk.CommandInstall).Item(DockerItem{Image: "busybox:stable", Name: "devex-h"}).Build()
			Expect(run(req)).To(Equal([]sdktest.Call{
				elevated(inspect...),
				elevated("run", "-d", "--name", "devex-h", "busybox:stable"),
			}))
		})

		DescribeTable("runs container commands there", func(command string, want ...[]string) {
			calls := make([]sdktest.Call, 0, len(want))
			for _, args := range want {
				calls = append(calls, elevated(args...))
			}
			Expect(run(sdktest.NewRequest(command).Item(DockerItem{Container: "devex-h"}).Build())).To(Equal(calls))
		},
			Entry("start", "start", []string{"start", "devex-h"}),
			Entry("stop", "stop", []string{"stop", "devex-h"}),
			Entry("uninstall", sdk.CommandUninstall, []string{"stop", "devex-h"}, []string{"rm", "devex-h"}),
			Entry("is-installed", sdk.CommandIsInstalled, []string{"ps", "-a", "--format", "{{.Names}}"}),
		)

		It("runs standalone docker-compose there", func() {
			recorder.Script("docker", []string{"compose", "version"}, sdktest.Response{ExitCode: 1})
			Expect(run(sdktest.NewRequest("compose").Item(DockerItem{Subcommand: []string{"up"}}).Build())).To(Equal([]sdktest.Call{elevated("up")}))
		})
	})

	DescribeTable("stops with docker's own error when sudo can't reach the selected daemon",
		func(command string, endpoint sdktest.Response) {
			const denied = "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock"
			recorder.Fallback("docker", sdktest.Response{ExitCode: 1, Stderr: denied + "\n"})
			recorder.Script("docker", dockerEndpointArgs(), endpoint)

			_, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), sdktest.NewRequest(command).Item(DockerItem{PackagesItem: sdk.PackagesItem{ID: "devex-h"}}).Build())
			Expect(err).To(MatchError(And(ContainSubstring(denied), Not(ContainSubstring("log out and back in")))))
			Expect(recorder.Calls("docker")).NotTo(ContainElement(HaveField("ElevationRequested", true)))
		},
		// A remote daemon's own socket error reads like a local one.
		Entry("ssh, install", sdk.CommandInstall, sdktest.Response{Stdout: "ssh://me@far\n"}),
		Entry("ssh, is-installed", sdk.CommandIsInstalled, sdktest.Response{Stdout: "ssh://me@far\n"}),
		Entry("ssh, status", "status", sdktest.Response{Stdout: "ssh://me@far\n"}),
		Entry("unknown endpoint", sdk.CommandInstall, sdktest.Response{ExitCode: 1, Stderr: "context not found\n"}),
	)
})
