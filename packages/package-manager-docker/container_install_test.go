package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type captureLogger struct {
	messages []string
	warnings []string
	errors   []string
}

func (l *captureLogger) Printf(format string, args ...any) {
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
}

func (l *captureLogger) Println(msg string, args ...any) {
	if len(args) > 0 {
		l.messages = append(l.messages, fmt.Sprintf(msg, args...))
		return
	}
	l.messages = append(l.messages, msg)
}

func (l *captureLogger) Success(msg string, args ...any) {
	l.messages = append(l.messages, fmt.Sprintf(msg, args...))
}

func (l *captureLogger) Warning(msg string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(msg, args...))
}

func (l *captureLogger) ErrorMsg(msg string, args ...any) {
	l.errors = append(l.errors, fmt.Sprintf(msg, args...))
}

func (l *captureLogger) Info(msg string, _ ...any)           { l.messages = append(l.messages, msg) }
func (l *captureLogger) Warn(msg string, _ ...any)           { l.warnings = append(l.warnings, msg) }
func (l *captureLogger) Error(msg string, _ error, _ ...any) { l.errors = append(l.errors, msg) }
func (l *captureLogger) Debug(msg string, _ ...any)          { l.messages = append(l.messages, msg) }

var _ = Describe("Container install idempotency and error classification (#1011)", func() {
	const (
		socketDenied  = "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock\n"
		inspectFormat = "{{.State.Status}}\t{{.Config.Image}}"
	)

	var (
		recorder *sdktest.Recorder
		logger   *captureLogger
	)

	newPlugin := func() *DockerInstaller {
		p := NewDockerPlugin()
		p.SetLogger(logger)
		p.systemdRunDir = GinkgoT().TempDir()
		p.goos = "linux"
		p.dockerPIDFile = filepath.Join(GinkgoT().TempDir(), "docker.pid")
		p.procRoot = GinkgoT().TempDir()
		p.systemBinaryDirs = []string{}
		return p
	}

	inspectArgs := func(name string) []string {
		return []string{"container", "inspect", "--format", inspectFormat, name}
	}

	// dockerCalls is the argv log of the commands after the first docker info.
	dockerCalls := func(withSudo bool, commands ...[]string) []sdktest.Call {
		calls := []sdktest.Call{{Args: []string{"info"}}}
		if withSudo {
			calls = append(calls, sdktest.Call{Args: dockerEndpointArgs()})
		}
		for _, args := range commands {
			if withSudo {
				args = elevatedArgs(args...)
			}
			calls = append(calls, sdktest.Call{Args: args, ElevationRequested: withSudo})
		}
		return calls
	}

	BeforeEach(func() {
		logger = &captureLogger{}
		recorder = sdktest.NewRecorder(GinkgoT(), "docker", "dockerd")
	})

	DescribeTable("handles existing named containers without removing or recreating them",
		func(state string, withSudo bool, wantStatus sdk.ResultStatus, wantAction string, wantDockerArgs []string) {
			if withSudo && runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			if withSudo {
				recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
				scriptDockerEndpoint(recorder, defaultDockerSocket)
				recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 0})
			}
			for _, args := range [][]string{inspectArgs("devex-pg"), elevatedArgs(inspectArgs("devex-pg")...)} {
				recorder.Script("docker", args, sdktest.Response{Stdout: state + "\tpostgres:16\n"})
			}

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(DockerItem{Image: "postgres:16", Name: "devex-pg"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(wantStatus))

			if wantAction != "" {
				Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{{
					Kind:   "container",
					Action: wantAction,
					Name:   "devex-pg",
				}}))
			} else {
				Expect(resp.Results[0].Changes).To(BeEmpty())
				Expect(logger.messages).To(ContainElement(ContainSubstring("already running")))
			}

			commands := [][]string{inspectArgs("devex-pg")}
			if wantDockerArgs != nil {
				commands = append(commands, wantDockerArgs)
			}
			Expect(recorder.Calls("docker")).To(Equal(dockerCalls(withSudo, commands...)))
		},
		Entry("running without sudo", "running", false, sdk.StatusAlreadyInstalled, "", nil),
		Entry("running with sudo", "running", true, sdk.StatusAlreadyInstalled, "", nil),
		Entry("restarting without sudo", "restarting", false, sdk.StatusAlreadyInstalled, "", nil),
		Entry("restarting with sudo", "restarting", true, sdk.StatusAlreadyInstalled, "", nil),
		Entry("exited without sudo", "exited", false, sdk.StatusInstalled, "started", []string{"start", "devex-pg"}),
		Entry("exited with sudo", "exited", true, sdk.StatusInstalled, "started", []string{"start", "devex-pg"}),
		Entry("created without sudo", "created", false, sdk.StatusInstalled, "started", []string{"start", "devex-pg"}),
		Entry("created with sudo", "created", true, sdk.StatusInstalled, "started", []string{"start", "devex-pg"}),
		Entry("paused without sudo", "paused", false, sdk.StatusInstalled, "unpaused", []string{"unpause", "devex-pg"}),
		Entry("paused with sudo", "paused", true, sdk.StatusInstalled, "unpaused", []string{"unpause", "devex-pg"}),
	)

	DescribeTable("runs docker run when inspect reports the container is missing",
		func(stderr string, withSudo bool) {
			if withSudo && runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			if withSudo {
				recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
				scriptDockerEndpoint(recorder, defaultDockerSocket)
				recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 0})
			}
			for _, args := range [][]string{inspectArgs("devex-pg"), elevatedArgs(inspectArgs("devex-pg")...)} {
				recorder.Script("docker", args, sdktest.Response{ExitCode: 1, Stderr: stderr})
			}

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(DockerItem{Image: "postgres:16", Name: "devex-pg"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("docker")).To(Equal(dockerCalls(withSudo,
				inspectArgs("devex-pg"), []string{"run", "-d", "--name", "devex-pg", "postgres:16"})))
		},
		Entry("older client No such container", "Error: No such container: devex-pg\n", false),
		Entry("newer client No such object", "Error response from daemon: no such object: devex-pg\n", true),
	)

	It("returns an error instead of treating an unexpected inspect failure as missing", func() {
		recorder.Script("docker", inspectArgs("devex-pg"), sdktest.Response{ExitCode: 1, Stderr: "Error response from daemon: bad request\n"})

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(DockerItem{Image: "postgres:16", Name: "devex-pg"}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
		Expect(err).To(HaveOccurred())
		for _, call := range recorder.Calls("docker") {
			Expect(call.Args[0]).NotTo(Equal("run"))
		}
	})

	It("warns with both image names when an existing container uses a different image", func() {
		recorder.Script("docker", inspectArgs("devex-pg"), sdktest.Response{Stdout: "running\tpostgres:15\n"})

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(DockerItem{Image: "postgres:16", Name: "devex-pg"}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(logger.warnings).To(ContainElement(And(
			ContainSubstring("postgres:15"),
			ContainSubstring("postgres:16"),
		)))
	})

	It("logs the image name rather than the last command argument when running a container with a command", func() {
		recorder.Script("docker", inspectArgs("sleeper"), sdktest.Response{ExitCode: 1, Stderr: "Error: No such container: sleeper\n"})

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(DockerItem{Image: "alpine:3.20", Name: "sleeper", Command: []string{"sleep", "3600"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(logger.messages).To(ContainElement(ContainSubstring("alpine:3.20")))
		Expect(logger.messages).NotTo(ContainElement(ContainSubstring("image: 3600")))
	})

	It("keeps results and the final summary truthful for a mix of running, stopped, and missing containers", func() {
		recorder.Script("docker", inspectArgs("c-run"), sdktest.Response{Stdout: "running\tredis:7\n"})
		recorder.Script("docker", inspectArgs("c-stop"), sdktest.Response{Stdout: "exited\tpostgres:16\n"})
		recorder.Script("docker", inspectArgs("c-new"), sdktest.Response{ExitCode: 1, Stderr: "No such object: c-new\n"})

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(DockerItem{Image: "redis:7", Name: "c-run"}).
			Item(DockerItem{Image: "postgres:16", Name: "c-stop"}).
			Item(DockerItem{Image: "alpine:3.20", Name: "c-new"}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(3))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[2].Status).To(Equal(sdk.StatusInstalled))
		Expect(logger.messages[len(logger.messages)-1]).To(And(
			ContainSubstring("2"),
			ContainSubstring("1 already running"),
		))
	})

	Context("failure classification", func() {
		DescribeTable("does not append the re-login hint when a sudo-run command fails on a healthy daemon",
			func(stderr string) {
				if runtime.GOOS == "windows" {
					Skip("sudo fallback is not supported on Windows")
				}
				recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
				scriptDockerEndpoint(recorder, defaultDockerSocket)
				recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 0})
				recorder.Script("docker", elevatedArgs(inspectArgs("devex-pg")...), sdktest.Response{ExitCode: 1, Stderr: "No such container: devex-pg\n"})
				recorder.Script("docker", elevatedArgs("run", "-d", "--name", "devex-pg", "postgres:16"), sdktest.Response{
					ExitCode: 125,
					Stderr:   stderr,
				})

				req := sdktest.NewRequest(sdk.CommandInstall).
					Item(DockerItem{Image: "postgres:16", Name: "devex-pg"}).
					Build()
				_, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).NotTo(ContainSubstring("log out and back in"))
				Expect(err.Error()).NotTo(ContainSubstring("daemon is not running"))
			},
			Entry("port already allocated", "Bind for 0.0.0.0:5432 failed: port is already allocated\n"),
			Entry("container name conflict", "Conflict. The container name \"/devex-pg\" is already in use\n"),
		)

		It("reports that the daemon is not running when a sudo-run command fails against a stopped daemon", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
			recorder.Script("docker", []string{"pull", "alpine:latest"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

			req := sdktest.NewRequest("pull").Item(DockerItem{Image: "alpine:latest"}).Build()
			_, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("daemon is not running"))
			Expect(err.Error()).To(ContainSubstring("systemctl"))
			Expect(err.Error()).NotTo(ContainSubstring("log out and back in"))
		})

		It("reports that the daemon is not running when a non-sudo command fails against a stopped daemon", func() {
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
			recorder.Script("docker", []string{"pull", "alpine:latest"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

			req := sdktest.NewRequest("pull").Item(DockerItem{Image: "alpine:latest"}).Build()
			_, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("daemon is not running"))
			Expect(err.Error()).To(ContainSubstring("systemctl"))
			Expect(err.Error()).NotTo(ContainSubstring("log out and back in"))
		})

		DescribeTable("when sudo itself refuses", func(daemonRunning bool, want, unwanted string) {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "pull", "alpine:latest"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
			// On Windows the SDK gives sudo other flags, so the fake sudo runs docker itself.
			for _, args := range [][]string{{"pull", "alpine:latest"}, elevatedArgs("pull", "alpine:latest")} {
				recorder.Script("docker", args, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			}

			req := sdktest.NewRequest("pull").Item(DockerItem{Image: "alpine:latest"}).Build()
			plugin := newPlugin()
			if daemonRunning {
				Expect(os.WriteFile(plugin.dockerPIDFile, []byte("4321\n"), 0o600)).To(Succeed())
				Expect(os.MkdirAll(filepath.Join(plugin.procRoot, "4321"), 0o700)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(plugin.procRoot, "4321", "comm"), []byte("dockerd\n"), 0o600)).To(Succeed())
			}
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(ContainSubstring(want), Not(ContainSubstring(unwanted)))))
			// The log must not promise a sudo that isn't used, or blame the group for a stopped daemon.
			Expect(logger.warnings).To(BeEmpty())
		},
			Entry("adds the re-login hint while the daemon runs", true, "log out and back in", "daemon is not running"),
			Entry("reports a stopped daemon that left its socket behind", false, "daemon is not running", "log out and back in"),
		)

		It("uses the sudo access path for is-installed <container> when the user is outside the docker group", func() {
			if runtime.GOOS == "windows" {
				Skip("sudo fallback is not supported on Windows")
			}
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: socketDenied})
			scriptDockerEndpoint(recorder, defaultDockerSocket)
			recorder.Script("sudo", []string{"--", "docker", "--host", defaultDockerSocket, "info"}, sdktest.Response{ExitCode: 0})
			recorder.Script("docker", elevatedArgs("ps", "-a", "--format", "{{.Names}}"), sdktest.Response{Stdout: "devex-pg\n"})

			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(DockerItem{Container: "devex-pg"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), newPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "devex-pg", Status: sdk.StatusInstalled}}))
			Expect(recorder.Calls("docker")).To(ContainElement(sdktest.Call{
				Args:               elevatedArgs("ps", "-a", "--format", "{{.Names}}"),
				ElevationRequested: true,
			}))
		})

		It("gives a non-systemd start hint when systemd is absent", func() {
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
			recorder.Script("docker", []string{"pull", "alpine:latest"}, sdktest.Response{ExitCode: 1})
			plugin := newPlugin()
			plugin.systemdRunDir = filepath.Join(GinkgoT().TempDir(), "missing")

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("pull").Item(DockerItem{Image: "alpine:latest"}).Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("daemon is not running"))
			Expect(err.Error()).To(ContainSubstring("service manager"))
		})
	})
})
