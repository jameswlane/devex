//go:build !windows

package tui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Docker readiness and daemon repair (#777, #778)", func() {
	var (
		home    string
		pathDir string
	)

	writeExecutable := func(dir, name, content string) {
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		if content == "" {
			content = "#!/bin/sh\n"
		}
		Expect(os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755)).To(Succeed())
	}

	linuxDockerAptApp := func(conflicts ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:        "Docker",
			Category:    "Development Tools",
			Description: "Docker Engine",
			Verify:      types.Verify{Binary: "docker"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				SystemRequirements: types.SystemRequirements{
					ConflictingPackages: conflicts,
				},
				Config: map[string]any{
					"packages": []string{"docker-ce", "docker-ce-cli"},
					"sources": []map[string]any{{
						"name":            "docker",
						"uri":             "https://download.docker.com/linux/ubuntu",
						"suites":          []string{"noble"},
						"components":      []string{"stable"},
						"key_url":         "https://download.docker.com/linux/ubuntu/gpg",
						"key_fingerprint": "9DC858229FC7DD38854AE2D88D81803C0EBFCD88",
					}},
				},
			}},
		}
	}

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		pathDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", pathDir)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(presence.SetSystemBinaryDirsForTesting([]string{}))
	})

	Describe("InstalledApps for Docker", func() {
		It("marks Docker installed on Linux only when DockerReady reports satisfied", func() {
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return true, true
			}))
			Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{linuxDockerAptApp()})).To(HaveKey("Docker"))
		})

		It("does not mark Docker installed on Linux when DockerReady reports not satisfied even if docker binary exists", func() {
			writeExecutable(pathDir, "docker", "")
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return false, true
			}))
			Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{linuxDockerAptApp()})).NotTo(HaveKey("Docker"))
		})

		It("does not mark Docker installed on Linux when DockerReady is unknown even if docker binary exists", func() {
			writeExecutable(pathDir, "docker", "")
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return false, false
			}))
			Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{linuxDockerAptApp()})).NotTo(HaveKey("Docker"))
		})

		It("keeps the plain binary check on macOS without consulting DockerReady", func() {
			DeferCleanup(types.PinCatalogOSForTesting("darwin"))
			called := false
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				called = true
				return false, true
			}))
			macDocker := types.CrossPlatformApp{
				Name:   "Docker",
				Verify: types.Verify{Binary: "docker"},
				Install: []types.InstallOption{{
					Provider:  "brew",
					Platforms: []string{"macos"},
					Config:    map[string]any{"packages": []string{"docker"}, "cask": true},
				}},
			}
			Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{macDocker})).NotTo(HaveKey("Docker"))
			writeExecutable(pathDir, "docker", "")
			Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{macDocker})).To(HaveKey("Docker"))
			Expect(called).To(BeFalse())
		})
	})

	Describe("preparePackageRun repair instead of reinstall", func() {
		var (
			recorded   []sdk.Request
			pluginCmds []string
			pluginErr  error
		)

		BeforeEach(func() {
			sdktest.NewRecorder(GinkgoT())
			recorded = nil
			pluginCmds = nil
			pluginErr = nil

			origProvider := runProviderRequest
			runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				recorded = append(recorded, req)
				results := make([]sdk.Result, 0, len(req.Items))
				for _, raw := range req.Items {
					var env struct {
						ID string `json:"id"`
					}
					_ = json.Unmarshal(raw, &env)
					status := sdk.StatusInstalled
					if req.Command == sdk.CommandIsInstalled {
						status = sdk.StatusNotInstalled
					}
					res := sdk.Result{Item: env.ID, Status: status}
					if req.Command == "add-repository" {
						res.Data = json.RawMessage(`{"lists":"refreshed"}`)
					}
					results = append(results, res)
				}
				return sdk.Response{Results: results}, nil
			}
			DeferCleanup(func() { runProviderRequest = origProvider })

			origPluginCmd := runPluginCommand
			runPluginCommand = func(_ context.Context, command string) error {
				pluginCmds = append(pluginCmds, command)
				return pluginErr
			}
			DeferCleanup(func() { runPluginCommand = origPluginCmd })

			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return false, true
			}))
		})

		It("repairs an existing daemon in an sbin dir without docker CLI and sends no apt request", func() {
			sbinDir := GinkgoT().TempDir()
			writeExecutable(sbinDir, "dockerd", "")
			DeferCleanup(presence.SetSystemBinaryDirsForTesting([]string{sbinDir}))

			apps := []types.CrossPlatformApp{linuxDockerAptApp()}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(Succeed())
			Expect(pluginCmds).To(Equal([]string{installers.DockerEnsureInstalledCommand}))
			Expect(si.batch.preinstalled).To(HaveKey("Docker"))
			Expect(si.batch.batchInstalled).NotTo(HaveKey("Docker"))
			Expect(si.batch.batchErrors).NotTo(HaveKey("Docker"))
			Expect(recorded).To(BeEmpty())
		})

		It("records a batch error on repair failure and stops apt install and source setup", func() {
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
			pluginErr = errors.New("systemd failed to start docker.service")

			docker := linuxDockerAptApp()
			postgres := types.CrossPlatformApp{
				Name:      "PostgreSQL",
				DependsOn: []string{"Docker"},
				Install: []types.InstallOption{{
					Provider:  "docker",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"postgres:16"}},
				}},
			}
			apps := []types.CrossPlatformApp{docker, postgres}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(Succeed())
			Expect(pluginCmds).To(Equal([]string{installers.DockerEnsureInstalledCommand}))
			Expect(si.batch.preinstalled).NotTo(HaveKey("Docker"))
			Expect(si.batch.batchErrors["Docker"]).To(MatchError(ContainSubstring("systemd failed to start docker.service")))
			Expect(recorded).To(BeEmpty())
		})

		It("stops a plugin-provider Docker entry too when repair fails", func() {
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
			pluginErr = errors.New("daemon failed to start")

			docker := types.CrossPlatformApp{
				Name:        "Docker",
				Category:    "Development Tools",
				Description: "Docker Engine",
				Verify:      types.Verify{Binary: "docker"},
				Install: []types.InstallOption{{
					ID:        "dnf",
					Provider:  types.InstallMethodPlugin,
					Platforms: []string{"linux"},
					Config: map[string]any{
						"packages": []string{"package-manager-docker@0.1.9", "ensure-installed"},
						"options":  map[string]any{"flags": []string{"--add-user"}},
					},
				}},
			}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			err := si.InstallApps(context.Background(), []types.CrossPlatformApp{docker}, config.CrossPlatformSettings{HomeDir: home})
			Expect(err).To(MatchError(ContainSubstring("daemon failed to start")))
			// Repair ran once in preparePackageRun; the per-app lifecycle never retried it.
			Expect(pluginCmds).To(HaveLen(1))
		})

		It("sends a CLI-only host (no dockerd) through the normal catalog apt install", func() {
			writeExecutable(pathDir, "docker", "")
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return false }))

			apps := []types.CrossPlatformApp{linuxDockerAptApp()}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(Succeed())
			Expect(pluginCmds).To(BeEmpty())
			Expect(si.batch.batchInstalled).To(HaveKey("Docker"))
			Expect(recorded).To(HaveLen(1))
			Expect(recorded[0].Command).To(Equal(sdk.CommandInstall))
		})

		DescribeTable("retries an unfinished Docker install only when the daemon is still docker-ce's", func(dockerCE bool) {
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
			DeferCleanup(installers.SetDockerCEInstalledForTesting(func() bool { return dockerCE }))
			repo := mocks.NewMockRepository()
			Expect(RecordLifecycle(repo, "Docker", false)).To(Succeed())

			apps := []types.CrossPlatformApp{linuxDockerAptApp()}
			si := NewStreamingInstaller(nil, repo, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(Succeed())
			// Setup's preview must agree with what the install does.
			Expect(SkippableInstalledApps(repo, apps, map[string]bool{"Docker": true})).To(HaveLen(map[bool]int{true: 0, false: 1}[dockerCE]))
			if dockerCE {
				Expect(pluginCmds).To(BeEmpty())
				Expect(si.batch.batchInstalled).To(HaveKey("Docker"))
				Expect(recorded).To(HaveLen(1))
				Expect(recorded[0].Command).To(Equal(sdk.CommandInstall))
			} else {
				Expect(pluginCmds).To(Equal([]string{installers.DockerEnsureInstalledCommand}))
				Expect(si.batch.batchInstalled).To(BeEmpty())
				Expect(recorded).To(BeEmpty())
			}
		},
			Entry("DevEx's docker-ce", true),
			Entry("a daemon the user installed after DevEx's install failed", false),
		)

		It("repairs a stopped docker.io host without rejecting it via conflicting_packages", func() {
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
			// Fake dpkg-query that reports docker.io as installed; it must never block repair.
			dpkgDir := GinkgoT().TempDir()
			writeExecutable(dpkgDir, "dpkg-query", "#!/bin/sh\necho installed\n")
			GinkgoT().Setenv("PATH", dpkgDir+":"+os.Getenv("PATH")+":/usr/bin:/bin")

			apps := []types.CrossPlatformApp{linuxDockerAptApp("docker.io", "containerd", "runc")}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(Succeed())
			Expect(pluginCmds).To(Equal([]string{installers.DockerEnsureInstalledCommand}))
			Expect(si.batch.preinstalled).To(HaveKey("Docker"))
			Expect(si.batch.batchErrors).NotTo(HaveKey("Docker"))
			Expect(recorded).To(BeEmpty())
		})
	})

	Describe("executeDockerInstall container lifecycle and sudo detection", func() {
		var (
			binDir   string
			logPath  string
			stateDir string
		)

		readLog := func() []string {
			data, err := os.ReadFile(logPath)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			Expect(err).NotTo(HaveOccurred())
			trimmed := strings.TrimSpace(string(data))
			if trimmed == "" {
				return nil
			}
			return strings.Split(trimmed, "\n")
		}

		writeFakeDocker := func(script string) {
			writeExecutable(binDir, "docker", script)
		}

		BeforeEach(func() {
			binDir = GinkgoT().TempDir()
			stateDir = GinkgoT().TempDir()
			logPath = filepath.Join(stateDir, "calls.log")
			// Fake sudo logs the invocation and forwards to the target command on PATH.
			writeExecutable(binDir, "sudo", "#!/bin/sh\n"+
				"printf 'sudo %s\\n' \"$*\" >> '"+logPath+"'\n"+
				"if [ \"$1\" = \"-n\" ]; then shift; fi\n"+
				"exec \"$@\"\n")
			GinkgoT().Setenv("PATH", binDir+":/usr/bin:/bin")
		})

		postgresApp := func() (types.CrossPlatformApp, types.InstallOption) {
			opt := types.InstallOption{
				Provider:  "docker",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"options": map[string]any{
						"command": "docker run -d --name postgres16 postgres:16",
					},
				},
			}
			return types.CrossPlatformApp{Name: "PostgreSQL", Install: []types.InstallOption{opt}}, opt
		}

		It("leaves an existing running container unchanged", func() {
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"case \"$1 $2\" in\n" +
				"  'info ') exit 0 ;;\n" +
				"  'container inspect') echo running; exit 0 ;;\n" +
				"esac\n" +
				"exit 1\n")

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.executeDockerInstall(context.Background(), app, &opt)).To(Succeed())
			calls := readLog()
			Expect(calls).NotTo(ContainElement(ContainSubstring("start")))
			Expect(calls).NotTo(ContainElement(ContainSubstring("unpause")))
			Expect(calls).NotTo(ContainElement(ContainSubstring("run ")))
			Expect(calls).NotTo(ContainElement(ContainSubstring("rm ")))
		})

		It("starts an existing exited container without removing or recreating it", func() {
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"case \"$1 $2\" in\n" +
				"  'info ') exit 0 ;;\n" +
				"  'container inspect') echo exited; exit 0 ;;\n" +
				"  'start postgres16') exit 0 ;;\n" +
				"esac\n" +
				"exit 1\n")

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.executeDockerInstall(context.Background(), app, &opt)).To(Succeed())
			calls := readLog()
			Expect(calls).To(ContainElement("docker start postgres16"))
			Expect(calls).NotTo(ContainElement(ContainSubstring("run ")))
			Expect(calls).NotTo(ContainElement(ContainSubstring("rm ")))
		})

		It("unpauses an existing paused container without removing or recreating it", func() {
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"case \"$1 $2\" in\n" +
				"  'info ') exit 0 ;;\n" +
				"  'container inspect') echo paused; exit 0 ;;\n" +
				"  'unpause postgres16') exit 0 ;;\n" +
				"esac\n" +
				"exit 1\n")

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			Expect(si.executeDockerInstall(context.Background(), app, &opt)).To(Succeed())
			calls := readLog()
			Expect(calls).To(ContainElement("docker unpause postgres16"))
			Expect(calls).NotTo(ContainElement(ContainSubstring("run ")))
			Expect(calls).NotTo(ContainElement(ContainSubstring("rm ")))
		})

		It("fails when starting an existing exited container fails and never removes or recreates it", func() {
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"case \"$1 $2\" in\n" +
				"  'info ') exit 0 ;;\n" +
				"  'container inspect') echo exited; exit 0 ;;\n" +
				"  'start postgres16') echo 'Error response from daemon: port is already allocated' >&2; exit 1 ;;\n" +
				"esac\n" +
				"exit 1\n")

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)

			err := si.executeDockerInstall(context.Background(), app, &opt)
			Expect(err).To(MatchError(ContainSubstring("port is already allocated")))
			calls := readLog()
			Expect(calls).To(ContainElement("docker start postgres16"))
			Expect(calls).NotTo(ContainElement(ContainSubstring("run ")))
			Expect(calls).NotTo(ContainElement(ContainSubstring("rm ")))
		})

		It("selects sudo only for socket permission-denied docker info failures, not daemon-stopped failures", func() {
			// Non-permission failure: daemon stopped.
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"if [ \"$1\" = info ]; then\n" +
				"  echo 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?' >&2\n" +
				"  exit 1\n" +
				"fi\n" +
				"exit 1\n")
			Expect(dockerSudoHost(context.Background())).To(BeEmpty())

			// Permission denied (mixed case) must select sudo and use sudo for start.
			Expect(os.Remove(logPath)).To(Succeed())
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"[ \"$1\" = --host ] && shift 2\n" +
				"case \"$1 $2\" in\n" +
				"  'context inspect') echo unix:///var/run/docker.sock; exit 0 ;;\n" +
				"  'info ') echo 'Permission Denied while trying to connect to the Docker daemon socket' >&2; exit 1 ;;\n" +
				"  'container inspect') echo exited; exit 0 ;;\n" +
				"  'start postgres16') exit 0 ;;\n" +
				"esac\n" +
				"exit 1\n")
			Expect(dockerSudoHost(context.Background())).To(Equal("unix:///var/run/docker.sock"))

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.executeDockerInstall(context.Background(), app, &opt)).To(Succeed())
			calls := readLog()
			Expect(calls).To(ContainElement("sudo -n docker --host unix:///var/run/docker.sock start postgres16"))
		})

		// The fake sudo drops the environment, as the real one does, and the
		// fake docker resolves its daemon the way the real CLI does.
		DescribeTable("uses only the daemon this session selected (#1424)", func(env, value, daemon string, viaSudo bool) {
			GinkgoT().Setenv("DOCKER_HOST", "")
			GinkgoT().Setenv("DOCKER_CONTEXT", "")
			GinkgoT().Setenv(env, value)
			// macOS elevates through its own prompt, which ignores the fake sudo.
			originalAdapter := sdk.DefaultPrivilegeAdapter
			DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = originalAdapter })
			sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{LookPath: exec.LookPath}
			writeExecutable(binDir, "sudo", "#!/bin/sh\nwhile [ \"$1\" = -n ] || [ \"$1\" = -- ]; do shift; done\nexec env -i AS_ROOT=1 PATH=\"$PATH\" \"$@\"\n")
			writeFakeDocker("#!/bin/sh\n" +
				"endpoint=unix:///var/run/docker.sock\n" +
				"[ \"$DOCKER_CONTEXT\" = other ] && endpoint=unix:///var/tmp/other.sock\n" +
				"[ -n \"$DOCKER_HOST\" ] && endpoint=$DOCKER_HOST\n" +
				"[ \"$1\" = --host ] && { endpoint=$2; shift 2; }\n" +
				"[ \"$1 $2\" = 'context inspect' ] && { echo \"$endpoint\"; exit 0; }\n" +
				"echo \"$endpoint root=${AS_ROOT:-0} $1\" >> '" + logPath + "'\n" +
				"[ -z \"$AS_ROOT\" ] && { echo 'permission denied while trying to connect to the docker API at unix:///var/run/docker.sock' >&2; exit 1; }\n" +
				"[ \"$1\" = container ] && exit 1\n" +
				"exit 0\n")

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			err := si.executeDockerInstall(context.Background(), app, &opt)
			Expect(readLog()).To(HaveEach(HavePrefix(daemon + " ")))
			if viaSudo {
				Expect(err).NotTo(HaveOccurred())
				Expect(readLog()).To(ContainElement(daemon + " root=1 run"))
			} else {
				Expect(err).To(HaveOccurred())
				Expect(readLog()).To(HaveEach(ContainSubstring("root=0")))
			}
		},
			Entry("DOCKER_HOST", "DOCKER_HOST", "unix:///var/tmp/other.sock", "unix:///var/tmp/other.sock", true),
			Entry("a docker context", "DOCKER_CONTEXT", "other", "unix:///var/tmp/other.sock", true),
			Entry("a remote daemon that sudo can't reach", "DOCKER_HOST", "ssh://me@far", "ssh://me@far", false),
			Entry("a socket path that an install command can't carry", "DOCKER_HOST", "unix:///var/tmp/a b.sock", "unix:///var/tmp/a b.sock", false),
		)

		DescribeTable("runs the same containers as a non-interactive install (#1476)", func(section map[string]any, want ...string) {
			writeFakeDocker("#!/bin/sh\n[ \"$1\" = run ] && echo \"docker $*\" >> '" + logPath + "'\n[ \"$1\" = container ] && [ \"$5\" != other ] && exit 1\necho running\n")
			opt := types.InstallOption{Provider: "docker", Config: section}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.executeDockerInstall(context.Background(), types.CrossPlatformApp{Name: "tool"}, &opt)).To(Succeed())
			Expect(readLog()).To(Equal(want))
		},
			Entry("an image with a command", map[string]any{"options": map[string]any{"command": "docker run app:1 true"}}, "docker run app:1 true"),
			// --name after the image is the container's, and other is running.
			Entry("a command with its own --name", map[string]any{"options": map[string]any{"command": "docker run app:1 serve --name other"}}, "docker run app:1 serve --name other"),
			Entry("several images", map[string]any{"packages": []string{"redis:7", "valkey:8"}, "options": map[string]any{"flags": []string{"-d"}}}, "docker run -d redis:7", "docker run -d valkey:8"),
		)

		DescribeTable("reports a stopped daemon that left its socket behind instead of blaming the docker group", func(message string) {
			writeFakeDocker("#!/bin/sh\n" +
				"printf 'docker %s\\n' \"$*\" >> '" + logPath + "'\n" +
				"[ \"$1\" = context ] && { echo unix:///var/run/docker.sock; exit 0; }\n" +
				"if grep -q '^sudo' '" + logPath + "'; then echo '" + message + "' >&2; else echo 'permission denied while trying to connect to the Docker daemon socket' >&2; fi\n" +
				"exit 1\n")

			app, opt := postgresApp()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.executeDockerInstall(context.Background(), app, &opt)).To(MatchError(ContainSubstring("docker daemon is not running")))
			Expect(readLog()).To(Equal([]string{
				"docker info",
				"docker context inspect --format {{.Endpoints.docker.Host}}",
				"sudo -n docker --host unix:///var/run/docker.sock info",
				"docker --host unix:///var/run/docker.sock info",
			}))
		},
			Entry("Docker 28 and older", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"),
			Entry("Docker 29", "failed to connect to the docker API at unix:///var/run/docker.sock; check if the path is correct and if the daemon is running"),
		)
	})
})
