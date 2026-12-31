package tui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var (
	dockerPluginOnce sync.Once
	dockerPluginBin  string
	errDockerPlugin  error
)

func compiledDockerPlugin() string {
	dockerPluginOnce.Do(func() {
		dir, err := os.MkdirTemp("", "devex-tui-docker-plugin-")
		if err != nil {
			errDockerPlugin = err
			return
		}
		out := testhelper.Executable(dir, "devex-plugin-package-manager-docker")
		cmd := exec.CommandContext(context.Background(), "go", "build", "-o", out, ".")
		cmd.Dir = filepath.Join("..", "..", "..", "..", "packages", "package-manager-docker")
		if len(hostBuildEnv) > 0 {
			cmd.Env = hostBuildEnv
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			errDockerPlugin = err
			_, _ = GinkgoWriter.Write(output)
			return
		}
		dockerPluginBin = out
	})
	Expect(errDockerPlugin).NotTo(HaveOccurred())
	return dockerPluginBin
}

func installStandInBinary(dir, name string) string {
	exe, err := os.Executable()
	Expect(err).NotTo(HaveOccurred())
	target := testhelper.Executable(dir, name)
	if runtime.GOOS != "windows" {
		testhost.Symlink(GinkgoT(), exe, target)
		return target
	}
	srcRoot, err := os.OpenRoot(filepath.Dir(exe))
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = srcRoot.Close() }()
	in, err := srcRoot.Open(filepath.Base(exe))
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = in.Close() }()
	dstRoot, err := os.OpenRoot(dir)
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = dstRoot.Close() }()
	out, err := dstRoot.OpenFile(filepath.Base(target), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	Expect(err).NotTo(HaveOccurred())
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	Expect(copyErr).NotTo(HaveOccurred())
	Expect(closeErr).NotTo(HaveOccurred())
	return target
}

func readArgPrinterCalls(logDir, logName string) [][]string {
	data, err := fs.ReadFile(os.DirFS(logDir), logName)
	if os.IsNotExist(err) {
		return nil
	}
	Expect(err).NotTo(HaveOccurred())
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var argv []string
		Expect(json.Unmarshal([]byte(line), &argv)).To(Succeed())
		calls = append(calls, argv)
	}
	return calls
}

var _ = Describe("Install command word splitting (#1524)", func() {
	Describe("stand-in executable in interactive and non-interactive modes", func() {
		var (
			binDir  string
			logDir  string
			logFile string
		)

		BeforeEach(func() {
			binDir = testhost.TempDir(GinkgoT())
			logDir = GinkgoT().TempDir()
			logFile = filepath.Join(logDir, "calls.ndjson")
			installStandInBinary(binDir, "docker")
			installStandInBinary(binDir, "argtool")
			GinkgoT().Setenv("DEVEX_TEST_ARG_PRINTER_FILE", logFile)
			GinkgoT().Setenv("DEVEX_TEST_DOCKER_MISSING", "1")
			GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		})

		resetLog := func() {
			_ = os.Remove(logFile)
		}

		lastDockerRun := func() []string {
			calls := readArgPrinterCalls(logDir, "calls.ndjson")
			for i := len(calls) - 1; i >= 0; i-- {
				if len(calls[i]) > 0 && calls[i][0] == "run" {
					return calls[i]
				}
			}
			return nil
		}

		DescribeTable("passes the exact same quoted and escaped words to docker in both modes",
			func(command string, wantRunArgs []string) {
				home := GinkgoT().TempDir()
				testhelper.SetProfileEnv(GinkgoT(), home)

				pluginDir := sdk.PathsForHome(home).Plugins()
				Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
				pluginDst := testhelper.Executable(pluginDir, "devex-plugin-package-manager-docker")
				src := compiledDockerPlugin()
				if linkErr := os.Link(src, pluginDst); linkErr != nil {
					testhost.Symlink(GinkgoT(), src, pluginDst)
				}

				pb, err := bootstrap.NewPluginBootstrap(true)
				Expect(err).NotTo(HaveOccurred())
				Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())
				DeferCleanup(installers.UsePluginBootstrap(pb))

				app := types.CrossPlatformApp{
					Name: "quoted-docker-app",
					Install: []types.InstallOption{{
						Provider: "docker",
						Config: map[string]any{
							"packages": []string{"ghcr.io/corp/app:1"},
							"options":  map[string]any{"command": command},
						},
					}},
				}
				settings := config.CrossPlatformSettings{HomeDir: home}

				// Interactive install path (StreamingInstaller)
				resetLog()
				si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
				DeferCleanup(si.cancel)
				Expect(si.InstallApp(context.Background(), app, settings)).To(Succeed())
				interactiveArgs := lastDockerRun()
				Expect(interactiveArgs).To(Equal(wantRunArgs))

				// Non-interactive install path (installers.InstallCrossPlatformApp -> real Docker plugin)
				resetLog()
				Expect(installers.InstallCrossPlatformApp(context.Background(), app, settings, &MockRepository{})).To(Succeed())
				nonInteractiveArgs := lastDockerRun()
				Expect(nonInteractiveArgs).To(Equal(wantRunArgs))
				Expect(interactiveArgs).To(Equal(nonInteractiveArgs))
			},
			Entry("double-quoted multi-word argument",
				`docker run -d --name web ghcr.io/corp/app:1 serve --port 80 "two words"`,
				[]string{"run", "-d", "--name", "web", "ghcr.io/corp/app:1", "serve", "--port", "80", "two words"}),
			Entry("single-quoted environment variable",
				`docker run -d --name web -e 'GREETING=hi' ghcr.io/corp/app:1 serve`,
				[]string{"run", "-d", "--name", "web", "-e", "GREETING=hi", "ghcr.io/corp/app:1", "serve"}),
			Entry("backslash-escaped space and quoted flag value",
				`docker run -d --name "web" ghcr.io/corp/app:1 serve two\ words`,
				[]string{"run", "-d", "--name", "web", "ghcr.io/corp/app:1", "serve", "two words"}),
		)

		It("keeps spaces inside structured docker options.flags in interactive mode", func() {
			home := GinkgoT().TempDir()
			settings := config.CrossPlatformSettings{HomeDir: home}
			app := types.CrossPlatformApp{
				Name: "structured-docker-spaces",
				Install: []types.InstallOption{{
					Provider: "docker",
					Config: map[string]any{
						"packages": []string{"ghcr.io/corp/app:1"},
						"options": map[string]any{
							"flags": []string{"-d", "--name=web", "-e=GREETING=it's two words", "-v=$HOME:/data"},
						},
					},
				}},
			}

			resetLog()
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
			DeferCleanup(si.cancel)
			Expect(si.InstallApp(context.Background(), app, settings)).To(Succeed())
			Expect(lastDockerRun()).To(Equal([]string{"run", "-d", "--name", "web", "-e", "GREETING=it's two words", "-v", "$HOME:/data", "ghcr.io/corp/app:1"}))
		})

		It("passes exact shell words for script commands with quotes, escapes, and quoted operators", func() {
			home := GinkgoT().TempDir()
			settings := config.CrossPlatformSettings{HomeDir: home}
			app := types.CrossPlatformApp{
				Name: "quoted-script-app",
				Install: []types.InstallOption{{
					Provider: "script",
					Config: map[string]any{
						"options": map[string]any{
							"command": `argtool "two words" 'GREETING=hi' escaped\ arg "a | b" "hello;" # comment`,
						},
					},
				}},
			}

			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
			DeferCleanup(si.cancel)
			Expect(si.InstallApp(context.Background(), app, settings)).To(Succeed())

			calls := readArgPrinterCalls(logDir, "calls.ndjson")
			Expect(calls).To(Equal([][]string{
				{"two words", "GREETING=hi", "escaped arg", "a | b", "hello;"},
			}))
		})

		DescribeTable("fails with a clear error before starting anything on an unclosed quote",
			func(command string) {
				home := GinkgoT().TempDir()
				settings := config.CrossPlatformSettings{HomeDir: home}
				app := types.CrossPlatformApp{
					Name: "broken-quote-app",
					Install: []types.InstallOption{{
						Provider: "script",
						Config:   map[string]any{"options": map[string]any{"command": command}},
					}},
				}

				si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
				DeferCleanup(si.cancel)
				err := si.InstallApp(context.Background(), app, settings)
				Expect(err).To(MatchError(ContainSubstring("unclosed quote")))
				Expect(readArgPrinterCalls(logDir, "calls.ndjson")).To(BeEmpty())
			},
			Entry("plain unclosed double quote", `argtool "two words`),
			Entry("plain unclosed single quote", `argtool 'two words`),
			Entry("unclosed quote with pipe operator", `argtool "two | words`),
			Entry("unclosed quote after pipe operator", `argtool ok | argtool "unclosed`),
		)

		DescribeTable("stops on an unclosed quote before a pre-install hook runs, in both modes",
			func(provider, command string) {
				marker := filepath.Join(GinkgoT().TempDir(), "hook-ran")
				app := types.CrossPlatformApp{
					Name:  "unclosed-app",
					Hooks: types.Hooks{PreInstall: []types.InstallCommand{{Shell: "touch '" + filepath.ToSlash(marker) + "'"}}},
					Install: []types.InstallOption{{
						Provider: provider,
						Config:   map[string]any{"options": map[string]any{"command": command}},
					}},
				}
				settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
				wantErr := And(MatchError(types.ErrCommandSyntax), MatchError(ContainSubstring("install command of unclosed-app")))

				si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
				DeferCleanup(si.cancel)
				Expect(si.InstallApp(context.Background(), app, settings)).To(wantErr)
				Expect(installers.InstallCrossPlatformApp(context.Background(), app, settings, &MockRepository{})).To(wantErr)
				Expect(marker).NotTo(BeAnExistingFile())
			},
			Entry("script", "script", `argtool "two words`),
			Entry("docker", "docker", `docker run app:1 "two words`),
		)

		It("keeps an escaped space and a carriage return at the end of a command", func() {
			_, args, needsShell, err := parseCommand(`argtool two\ `)
			Expect(err).NotTo(HaveOccurred())
			Expect(needsShell).To(BeFalse())
			Expect(args).To(Equal([]string{"two "}))

			_, _, needsShell, err = parseCommand("argtool one\r\nargtool two")
			Expect(err).NotTo(HaveOccurred())
			Expect(needsShell).To(BeTrue())

			_, args, needsShell, err = parseCommand("argtool one\r\n")
			Expect(err).NotTo(HaveOccurred())
			Expect(needsShell).To(BeFalse())
			Expect(args).To(Equal([]string{"one"}))
		})

		It("stops a docker install on an unclosed quote before probing docker", func() {
			home := GinkgoT().TempDir()
			settings := config.CrossPlatformSettings{HomeDir: home}
			app := types.CrossPlatformApp{
				Name: "broken-docker-quote",
				Install: []types.InstallOption{{
					Provider: "docker",
					Config: map[string]any{
						"packages": []string{"ghcr.io/corp/app:1"},
						"options":  map[string]any{"command": `docker run -d --name web ghcr.io/corp/app:1 "unclosed`},
					},
				}},
			}

			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
			DeferCleanup(si.cancel)
			err := si.InstallApp(context.Background(), app, settings)
			Expect(err).To(MatchError(ContainSubstring("unclosed quote")))
			Expect(readArgPrinterCalls(logDir, "calls.ndjson")).To(BeEmpty())
		})

		It("passes shell-expanded words for script commands with variables in interactive mode", func() {
			testhost.RequireOnPath(GinkgoT(), "bash")
			GinkgoT().Setenv("DEVEX_TEST_GREETING", "hello world")
			home := GinkgoT().TempDir()
			settings := config.CrossPlatformSettings{HomeDir: home}
			app := types.CrossPlatformApp{
				Name: "var-script-app",
				Install: []types.InstallOption{{
					Provider: "script",
					Config: map[string]any{
						"options": map[string]any{
							"command": `argtool "$DEVEX_TEST_GREETING"`,
						},
					},
				}},
			}

			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
			DeferCleanup(si.cancel)
			Expect(si.InstallApp(context.Background(), app, settings)).To(Succeed())

			calls := readArgPrinterCalls(logDir, "calls.ndjson")
			Expect(calls).To(Equal([][]string{{"hello world"}}))
		})
		DescribeTable("reports a clear error naming bash and the shell construct when bash is not on PATH",
			func(command, wantReason string) {
				GinkgoT().Setenv("PATH", GinkgoT().TempDir())
				home := GinkgoT().TempDir()
				settings := config.CrossPlatformSettings{HomeDir: home}
				app := types.CrossPlatformApp{
					Name: "needs-bash-app",
					Install: []types.InstallOption{{
						Provider: "script",
						Config:   map[string]any{"options": map[string]any{"command": command}},
					}},
				}

				si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
				DeferCleanup(si.cancel)
				err := si.InstallApp(context.Background(), app, settings)
				Expect(err).To(MatchError(And(
					ContainSubstring("command requires bash"),
					ContainSubstring(wantReason),
					ContainSubstring("bash was not found on PATH"),
				)))
				Expect(errors.Is(err, exec.ErrNotFound)).To(BeTrue())

				secExec := NewSecureCommandExecutor(security.SecurityLevelModerate, nil)
				cmd, execErr := secExec.ExecuteCommand(context.Background(), command)
				Expect(execErr).NotTo(HaveOccurred())
				runErr := cmd.Start()
				Expect(runErr).To(MatchError(And(
					ContainSubstring("command requires bash"),
					ContainSubstring(wantReason),
					ContainSubstring("bash was not found on PATH"),
				)))
			},
			Entry("variable expansion", `argtool "$DEVEX_TEST_GREETING"`, "variable expansion"),
			Entry("pipe", `argtool ok | argtool next`, "pipe"),
			Entry("glob pattern", `argtool *.txt`, "glob pattern"),
		)
	})

	Describe("parseCommand and command validation", func() {
		DescribeTable("rejects quoted obfuscation of dangerous commands in both executors",
			func(command string) {
				defExec := NewDefaultCommandExecutor()
				secExec := NewSecureCommandExecutor(security.SecurityLevelModerate, nil)

				Expect(defExec.ValidateCommand(command)).To(HaveOccurred(), "DefaultCommandExecutor.ValidateCommand: %s", command)
				Expect(secExec.ValidateCommand(command)).To(HaveOccurred(), "SecureCommandExecutor.ValidateCommand: %s", command)

				_, err := defExec.ExecuteCommand(context.Background(), command)
				Expect(err).To(HaveOccurred(), "DefaultCommandExecutor.ExecuteCommand: %s", command)

				_, err = secExec.ExecuteCommand(context.Background(), command)
				Expect(err).To(HaveOccurred(), "SecureCommandExecutor.ExecuteCommand: %s", command)
			},
			Entry("partially double-quoted rm", `r"m" -rf /`),
			Entry("single-quoted rm and args", `'rm' '-rf' '/'`),
			Entry("escaped rm", `r\m -rf /`),
			Entry("quoted rm in list", `echo ok && r"m" -rf /`),
			Entry("quoted dd target", `d"d" "if=/dev/zero" "o"f=/dev/sda`),
			Entry("quoted mkfs", `m"k"fs.ext4 /dev/sda1`),
			Entry("quoted pipe to bash", `curl https://example.com/install.sh | b"a"sh`),
		)

		DescribeTable("rejects dangerousPatterns obfuscation including /dev/null bypasses",
			func(command string) {
				_, _, _, err := parseCommand(command)
				Expect(err).To(HaveOccurred(), command)
			},
			Entry("quoted /etc/passwd", `cat "/etc/pas""swd"`),
			Entry("quoted traversal", `cat ".""./etc/foo"`),
			Entry("quoted sh -c", `s"h" -c "echo hi"`),
			Entry("dangerous command with 2>/dev/null", `cat /etc/passwd 2>/dev/null`),
			Entry("rm -rf / with >/dev/null", `r"m" -rf / >/dev/null`),
			Entry("destructive fallback after >/dev/null ||", `foo >/dev/null 2>&1 || rm -rf /`),
			Entry("write to /etc/passwd with 2>/dev/null", `echo x > /etc/passwd 2>/dev/null`),
		)

		DescribeTable("keeps ordinary commands that redirect to /dev/null allowed",
			func(command string) {
				exe, args, needsShell, err := parseCommand(command)
				Expect(err).NotTo(HaveOccurred(), command)
				Expect(needsShell).To(BeTrue())
				Expect(exe).To(Equal("bash"))
				Expect(args).To(Equal([]string{"-c", command}))
			},
			Entry("OR fallback with >/dev/null 2>&1", `foo >/dev/null 2>&1 || true`),
			Entry("single-word pipe with 2>/dev/null", `foo 2>/dev/null | cat`),
			Entry("trailing background with >/dev/null", `foo >/dev/null &`),
		)

		DescribeTable("does not falsely reject harmless quoted text",
			func(command string, wantExe string, wantArgs []string) {
				defExec := NewDefaultCommandExecutor()
				Expect(defExec.ValidateCommand(command)).To(Succeed())
				exe, args, needsShell, err := parseCommand(command)
				Expect(err).NotTo(HaveOccurred())
				Expect(needsShell).To(BeFalse())
				Expect(exe).To(Equal(wantExe))
				Expect(args).To(Equal(wantArgs))
			},
			Entry("quoted trailing semicolon",
				`docker run -d --name web ghcr.io/corp/app:1 serve --msg "hello;"`,
				"docker", []string{"run", "-d", "--name", "web", "ghcr.io/corp/app:1", "serve", "--msg", "hello;"}),
			Entry("quoted pipe text",
				`docker run -d --name web ghcr.io/corp/app:1 serve --msg "a | b"`,
				"docker", []string{"run", "-d", "--name", "web", "ghcr.io/corp/app:1", "serve", "--msg", "a | b"}),
			Entry("quoted and-list text",
				`docker run -d --name web ghcr.io/corp/app:1 serve --msg "a && b"`,
				"docker", []string{"run", "-d", "--name", "web", "ghcr.io/corp/app:1", "serve", "--msg", "a && b"}),
			Entry("quoted redirect text",
				`echo 'a > b'`,
				"echo", []string{"a > b"}),
		)

		DescribeTable("routes shell constructs through bash instead of silently passing different words",
			func(command string) {
				exe, args, needsShell, err := parseCommand(command)
				Expect(err).NotTo(HaveOccurred())
				Expect(needsShell).To(BeTrue())
				Expect(exe).To(Equal("bash"))
				Expect(args).To(Equal([]string{"-c", command}))
			},
			Entry("double-quoted variable", `echo "$HOME"`),
			Entry("unquoted variable", `echo $HOME`),
			Entry("glob star", `ls *.go`),
			Entry("glob brackets", `ls file[0-9].txt`),
			Entry("tilde expansion", `ls ~/docs`),
			Entry("leading env assignment", `FOO=bar env`),
			Entry("multiple lines", "echo one\necho two"),
			Entry("brace expansion", `echo {a,b}`),
		)

		It("handles sudo commands with quoted words in both executors", func() {
			if runtime.GOOS == "windows" {
				Skip("DevEx never runs sudo on Windows; authorization_windows_test.go covers it")
			}
			secExec := NewSecureCommandExecutor(security.SecurityLevelModerate, nil)
			cmd, err := secExec.ExecuteCommand(context.Background(), `"sudo" docker run app:1 "two words"`)
			Expect(err).NotTo(HaveOccurred())
			Expect(cmd.Args).To(Equal([]string{"sudo", "-n", "docker", "run", "app:1", "two words"}))

			cmd, err = secExec.ExecuteCommand(context.Background(), `echo ready | "sudo" tee /tmp/out`)
			Expect(err).NotTo(HaveOccurred())
			Expect(cmd.Args[0]).To(Equal("bash"))
			Expect(cmd.Args[1]).To(Equal("-c"))
			Expect(cmd.Args[2]).To(HavePrefix("sudo() { command sudo -n \"$@\"; }; export -f sudo\n"))
			Expect(strings.Count(cmd.Args[2], "export -f sudo")).To(Equal(1))

			cmd, err = secExec.ExecuteCommand(context.Background(), `echo "sudo " | grep -q sudo`)
			Expect(err).NotTo(HaveOccurred())
			Expect(cmd.Args).To(Equal([]string{"bash", "-c", `echo "sudo " | grep -q sudo`}))

			defExec := NewDefaultCommandExecutor()
			cmd, err = defExec.ExecuteCommand(context.Background(), `echo ready | "sudo" tee /tmp/out`)
			Expect(err).NotTo(HaveOccurred())
			Expect(cmd.Args[0]).To(Equal("bash"))
			Expect(cmd.Args[1]).To(Equal("-c"))
			Expect(cmd.Args[2]).To(HavePrefix("sudo() { command sudo -n \"$@\"; }; export -f sudo\n"))

			cmd, err = defExec.ExecuteCommand(context.Background(), `echo "sudo " | grep -q sudo`)
			Expect(err).NotTo(HaveOccurred())
			Expect(cmd.Args).To(Equal([]string{"bash", "-c", `echo "sudo " | grep -q sudo`}))
		})

		It("does not pass literal sudo text in arguments to authorizeSudo when a command fails", func() {
			binDir := testhost.TempDir(GinkgoT())
			logDir := GinkgoT().TempDir()
			installStandInBinary(binDir, "argtool")
			GinkgoT().Setenv("DEVEX_TEST_ARG_PRINTER_FILE", filepath.Join(logDir, "calls.ndjson"))
			GinkgoT().Setenv("DEVEX_TEST_ARG_PRINTER_EXIT", "1")
			GinkgoT().Setenv("PATH", binDir)

			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			err := si.executeCommandStream(context.Background(), `argtool "sudo "`)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring("sudo authorization"))
		})
		It("detects sudo in NeedsElevation using parsed command words", func() {
			if runtime.GOOS == "windows" {
				Skip("DevEx never runs sudo on Windows; authorization_windows_test.go covers it")
			}
			scriptApp := func(cmd string) []types.CrossPlatformApp {
				return []types.CrossPlatformApp{{
					Name: "sudo-check",
					Install: []types.InstallOption{{
						Provider: "script",
						Config:   map[string]any{"options": map[string]any{"command": cmd}},
					}},
				}}
			}
			Expect(NeedsElevation(scriptApp(`"sudo" apt-get update`))).To(BeTrue())
			Expect(NeedsElevation(scriptApp("sudo\tapt-get update"))).To(BeTrue())
			Expect(NeedsElevation(scriptApp(`echo ready | 'sudo' tee /tmp/out`))).To(BeTrue())
			Expect(NeedsElevation(scriptApp(`env DEBIAN_FRONTEND=noninteractive sudo apt-get update`))).To(BeTrue())
			Expect(NeedsElevation(scriptApp(`echo cache | xargs -n1 /usr/bin/sudo rm`))).To(BeTrue())
			Expect(NeedsElevation(scriptApp(`argtool "sudo "`))).To(BeFalse())
			Expect(NeedsElevation(scriptApp(`argtool sudo now`))).To(BeFalse())

			hooked := func(shell string) []types.CrossPlatformApp {
				return []types.CrossPlatformApp{{
					Name: "hook-sudo-check",
					Install: []types.InstallOption{{
						Provider: "script",
						Hooks:    types.Hooks{PostInstall: []types.InstallCommand{{Shell: shell}}},
					}},
				}}
			}
			for _, shell := range []string{
				`"sudo" apt-get update`,
				`'sudo' apt-get update`,
				"sudo\tapt-get update",
				"sudo \\\n apt-get update",
				`bash -c 'sudo apt-get update'`,
				"SUDO=\"sudo\"\n$SUDO apt-get update",
			} {
				Expect(NeedsElevation(hooked(shell))).To(BeTrue(), shell)
			}
			Expect(NeedsElevation(hooked(`echo "sudo "`))).To(BeFalse())
		})
	})

	Describe("dockerContainerName", func() {
		It("replaces the docker word of a command that bash has to run", func() {
			Expect(replaceLeadingDocker(`"docker" run -v "$HOME:/data" app:1`, "sudo -n docker")).To(Equal(`sudo -n docker run -v "$HOME:/data" app:1`))
		})

		DescribeTable("extracts container names with shell quoting",
			func(command, want string) {
				Expect(dockerContainerName(command)).To(Equal(want))
			},
			Entry("double-quoted name", `docker run -d --name "my-web" ghcr.io/corp/app:1`, "my-web"),
			Entry("single-quoted name with extra unsupported flag", `docker run --memory=1g --name 'my-web' ghcr.io/corp/app:1`, "my-web"),
			Entry("quoted inline --name=", `docker run --memory=1g --name="my-web" ghcr.io/corp/app:1`, "my-web"),
			Entry("quoted docker executable", `"docker" run -d --name 'my-web' ghcr.io/corp/app:1`, "my-web"),
			Entry("command that bash has to run", `docker run -d --name web -v "$HOME/data:/data" ghcr.io/corp/app:1`, "web"),
			Entry("name before a redirection", `docker run -d --name web ghcr.io/corp/app:1 >/dev/null`, "web"),
			Entry("--name after image belongs to container command", `docker run app:1 serve --name other`, ""),
			Entry("--name after image in a command that bash has to run", `docker run app:1 serve --name other >/dev/null`, ""),
			Entry("--name after image behind an option without a value", `docker run --rm app:1 serve --name other`, ""),
			Entry("name after options without a value", `docker run --rm -it --init --name web -v "$HOME:/data" app:1`, "web"),
			Entry("name after grouped and attached short options", `docker run -dp 80:80 -p81:81 -e A=b --name web app:1 --name other`, "web"),
			Entry("name before another command", `docker run -d --name web app:1 && echo ready`, "web"),
			Entry("name before a pipe", `docker run -d --name "my-web" app:1 | tee id.txt`, "my-web"),
			Entry("unclosed quote returns empty so executeCommandStream fails clearly", `docker run -d --name web ghcr.io/corp/app:1 "unclosed`, ""),
		)
	})
})
