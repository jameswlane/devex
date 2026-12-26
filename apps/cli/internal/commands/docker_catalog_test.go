package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Docker application catalog", func() {
	var docker types.CrossPlatformApp
	BeforeEach(func() {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "docker.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(yaml.Unmarshal(data, &docker)).To(Succeed())
	})

	It("returns the real Docker catalog entry when searching for docker", func() {
		settings := config.CrossPlatformSettings{}
		paths, err := filepath.Glob(filepath.Join("..", "..", "config", "applications", "*", "*.yaml"))
		Expect(err).NotTo(HaveOccurred())
		for _, path := range paths {
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, app)
		}
		var output bytes.Buffer
		cmd := commands.NewListCmd(mocks.NewMockRepository(), settings)
		cmd.SetOut(&output)
		cmd.SetArgs([]string{"available", "--search", "docker", "--format", "json"})
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		var apps []struct{ Name string }
		Expect(json.Unmarshal(output.Bytes(), &apps)).To(Succeed())
		Expect(apps).To(ContainElement(HaveField("Name", "Docker")))
		Expect(apps).To(ContainElement(HaveField("Name", "LazyDocker")))
	})

	DescribeTable("installs Docker Engine through the apt provider with a fingerprinted source on Debian and Ubuntu",
		func(distribution string, parents []string, channel, distroPath string) {
			opt, ok := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, DistributionLike: parents, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.ChannelName()).To(Equal(channel))
			Expect(opt.Provider).To(Equal("apt"))
			Expect(opt.Official).To(BeTrue())
			Expect(opt.SelfUpdating).To(BeTrue())
			Expect(opt.DependsOn).To(BeEmpty())
			Expect(opt.Packages()).To(Equal([]string{
				"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin",
			}))
			Expect(opt.UninstallCommand()).To(Equal("docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin"))
			Expect(opt.InstalledBinary()).To(Equal("docker"))
			Expect(opt.CleanupFiles()).To(BeEmpty())

			// No pre-install hooks so Docker joins the single apt batch.
			Expect(opt.Hooks.PreInstall).To(BeEmpty())
			Expect(opt.Hooks.PostInstall).To(HaveLen(1))
			hook := opt.Hooks.PostInstall[0]
			Expect(hook.Scope).To(Equal("system"))
			Expect(hook.Shell).To(ContainSubstring("DEVEX_INVOKING_USER"))
			Expect(hook.Shell).To(ContainSubstring("groupadd --system docker"))
			Expect(hook.Shell).To(ContainSubstring(`usermod -aG docker "$DEVEX_INVOKING_USER"`))
			Expect(hook.Shell).NotTo(ContainSubstring("sudo"))

			validator := security.NewCommandValidatorWithConfig(security.SecurityLevelModerate, nil)
			Expect(validator.ValidateCommandForApp(hook.Shell, docker.Name)).To(Succeed())
			if runtime.GOOS != "windows" {
				cmd := exec.CommandContext(context.Background(), "bash", "-n")
				cmd.Stdin = strings.NewReader(hook.Shell)
				output, synErr := cmd.CombinedOutput()
				Expect(synErr).NotTo(HaveOccurred(), "post_install hook syntax: %s", output)
			}

			Expect(opt.HasProviderSources()).To(BeTrue())
			rawSources, ok := opt.Config["sources"].([]any)
			Expect(ok).To(BeTrue())
			Expect(rawSources).To(HaveLen(1))
			src, ok := rawSources[0].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(src["name"]).To(Equal("docker"))
			Expect(src["uri"]).To(Equal("https://download.docker.com/linux/" + distroPath))
			Expect(src["suites"]).To(Equal([]any{"{codename}"}))
			Expect(src["components"]).To(Equal([]any{"stable"}))
			Expect(src["arch"]).To(Equal([]any{"amd64", "arm64", "armhf", "s390x", "ppc64el"}))
			Expect(src["key_url"]).To(Equal("https://download.docker.com/linux/" + distroPath + "/gpg"))
			Expect(src["key_fingerprint"]).To(Equal("9DC858229FC7DD38854AE2D88D81803C0EBFCD88"))
		},
		Entry("Ubuntu", "ubuntu", nil, "apt", "ubuntu"),
		Entry("Mint (Ubuntu derivative)", "linuxmint", []string{"ubuntu", "debian"}, "apt", "ubuntu"),
		Entry("Pop!_OS (Ubuntu derivative)", "pop", []string{"ubuntu", "debian"}, "apt", "ubuntu"),
		Entry("Debian", "debian", nil, "apt", "debian"),
	)

	// #1010: earlier releases recorded Docker on Debian under channel "apt";
	// the recorded channel must still resolve to Docker's Debian repository.
	DescribeTable("resolves a Docker install recorded under channel apt to the host's repository",
		func(distribution string, parents []string, distroPath string) {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: "linux", Distribution: distribution, DistributionLike: parents, Architecture: "amd64",
			}))
			Expect(docker.Channels()).To(ContainElement(types.ChannelInfo{
				Name: "apt", InstallMethod: "apt", Official: true, Default: true, Available: true,
			}))
			selected, channel, err := channels.ResolveForInstall(docker, channels.Preferences{}, "apt")
			Expect(err).NotTo(HaveOccurred())
			Expect(channel).To(Equal("apt"))
			rawSources, ok := selected.SelectedOption().Config["sources"].([]any)
			Expect(ok).To(BeTrue())
			Expect(rawSources).To(HaveLen(1))
			Expect(rawSources[0]).To(HaveKeyWithValue("uri", "https://download.docker.com/linux/"+distroPath))
		},
		Entry("Debian", "debian", nil, "debian"),
		Entry("Ubuntu", "ubuntu", []string{"debian"}, "ubuntu"),
	)

	It("previews devex install Docker on Debian with Docker recorded under channel apt (#1010)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64",
		}))
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("Docker")).To(Succeed())
		Expect(repo.Set(inventory.ReceiptKey("Docker"), `{"manager":"apt","channel":"apt","packages":["docker-ce","docker-ce-cli","containerd.io","docker-buildx-plugin","docker-compose-plugin"]}`)).To(Succeed())
		Expect(channels.InstalledChannelForApp(repo, docker)).To(Equal("apt"))

		var out, errOut bytes.Buffer
		cmd := commands.NewInstallCmd(repo, config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{docker}})
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		viper.Set("dry-run", true)
		DeferCleanup(func() { viper.Set("dry-run", false) })
		cmd.SetArgs([]string{"Docker", "--format", "json"})
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed(), "stdout: %s\nstderr: %s", out.String(), errOut.String())
		Expect(out.String()).To(ContainSubstring(`"channel":"apt"`))
	})

	DescribeTable("hands Docker Engine to the Docker plugin on Fedora, RHEL, and Arch",
		func(distribution string, parents []string, channel string) {
			opt, ok := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, DistributionLike: parents, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.ChannelName()).To(Equal(channel))
			Expect(opt.Provider).To(Equal(types.InstallMethodPlugin))
			Expect(opt.InstallCommand()).To(Equal("package-manager-docker@0.1.9 ensure-installed --add-user"))
			Expect(opt.UninstallCommand()).To(Equal("package-manager-docker@0.1.10 remove-engine"))
			Expect(opt.InstalledBinary()).To(Equal("docker"))
			Expect(opt.SelfUpdating).To(BeTrue())
			Expect(opt.Hooks.PreInstall).To(BeEmpty())
			Expect(opt.Hooks.PostInstall).To(BeEmpty())
			Expect(opt.CleanupFiles()).To(BeEmpty())
		},
		Entry("Fedora", "fedora", nil, "dnf"),
		Entry("RHEL", "rhel", nil, "dnf-rhel"),
		Entry("Arch", "arch", nil, "pacman"),
		Entry("Rocky", "rocky", []string{"rhel", "centos", "fedora"}, "dnf-rhel"),
		Entry("AlmaLinux", "almalinux", []string{"rhel", "centos", "fedora"}, "dnf-rhel"),
		Entry("Manjaro", "manjaro", []string{"arch"}, "pacman"),
	)

	It("uses Docker Desktop on macOS and Windows", func() {
		macOpt, hasMac := docker.SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})
		Expect(hasMac).To(BeTrue())
		Expect(macOpt.Provider).To(Equal("brew"))
		Expect(macOpt.Config).To(HaveKeyWithValue("cask", true))
		Expect(macOpt.Packages()).To(Equal([]string{"docker"}))
		Expect(macOpt.UninstallCommand()).To(BeEmpty())
		winOpt, hasWin := docker.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})
		Expect(hasWin).To(BeTrue())
		Expect(winOpt.UninstallCommand()).To(Equal("Docker.DockerDesktop"))
		Expect(winOpt.Provider).To(Equal("winget"))
		Expect(winOpt.InstallCommand()).To(Equal("Docker.DockerDesktop"))
	})
	DescribeTable("keeps apt for existing catalog applications on Debian/Ubuntu derivative distros", func(name string, linuxFallback bool) {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", name+".yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		ubuntuOpt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(ubuntuOpt.Provider).To(Equal("apt"))
		for _, id := range []string{"linuxmint", "pop", "elementary", "zorin"} {
			derivOpt, hasDeriv := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: id, DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64"})
			Expect(hasDeriv).To(BeTrue(), id)
			Expect(derivOpt).To(Equal(ubuntuOpt), id)
		}
		fallbackOpt, hasFallback := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "unmatched", Architecture: "amd64"})
		// eza, fd and zoxide had only a cargo option for other distros, and no
		// plugin provides cargo (#865).
		Expect(hasFallback).To(Equal(linuxFallback), "unmatched")
		if linuxFallback {
			Expect(fallbackOpt.Provider).NotTo(BeEmpty(), "unmatched")
		}
	}, Entry("bat", "bat", true), Entry("fzf", "fzf", true), Entry("ripgrep", "ripgrep", true), Entry("eza", "eza", false), Entry("fd-find", "fd-find", false), Entry("zoxide", "zoxide", false), Entry("tldr", "tldr", true))

	DescribeTable("preserves curlpipe release-archive primaries on Ubuntu and Debian", func(name, distro, version string) {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", name+".yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		selected, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Version: version, Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(selected.Provider).To(Equal("curlpipe"))
		Expect(isReleaseArchive(selected.DownloadURL())).To(BeTrue(), selected.DownloadURL())
		Expect(selected.InstalledBinary()).NotTo(BeEmpty())
		Expect(selected.Config["destination"]).NotTo(BeEmpty())
	},
		Entry("neovim Ubuntu 22.04", "neovim", "ubuntu", "22.04"),
		Entry("neovim Ubuntu 24.04", "neovim", "ubuntu", "24.04"),
		Entry("neovim Debian 12", "neovim", "debian", "12"),
		Entry("lazygit Ubuntu 22.04", "lazygit", "ubuntu", "22.04"),
		Entry("lazygit Ubuntu 24.04", "lazygit", "ubuntu", "24.04"),
		Entry("lazygit Debian 12", "lazygit", "debian", "12"),
	)

	DescribeTable("removes Docker data only with explicit opt-in after successful uninstall", func(flags []string, uninstallFails, cleanupFails bool, expectedCalls int) {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		// CI runners have Docker on PATH; this table runs with no engine or active containerd left.
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nexit 3\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		repo := mocks.NewMockRepository()
		dockerOpt, hasDockerOpt := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(hasDockerOpt).To(BeTrue())
		installer := &recordingInstaller{uninstallErrors: map[string]error{}}
		if uninstallFails {
			installer.uninstallErrors[dockerOpt.UninstallCommand()] = fmt.Errorf("package removal failed")
		}
		useRecordingInstaller(installer)
		calls := 0
		var cleanedDirs []string
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(actual context.Context, dirs []string) error {
			Expect(actual).To(Equal(ctx))
			calls++
			cleanedDirs = append([]string(nil), dirs...)
			if cleanupFails {
				return fmt.Errorf("permission denied")
			}
			return nil
		}))
		// Cleanup resolves the user home even for absolute config paths.
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		// Pin Linux apt config independently of the host distribution.
		configPath := filepath.Join(GinkgoT().TempDir(), "docker.conf")
		Expect(os.WriteFile(configPath, []byte("docker config"), 0600)).To(Succeed())
		app := types.AppConfig{ConfigFiles: []types.ConfigFile{{Destination: configPath}}, BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "apt", InstallCommand: dockerOpt.InstallCommand(), UninstallCommand: dockerOpt.UninstallCommand()}
		Expect(repo.SaveApp(app)).To(Succeed())
		definition, err := json.Marshal(types.CrossPlatformApp{
			Name:        "Docker",
			ConfigFiles: app.ConfigFiles,
			Install: []types.InstallOption{{
				Provider: app.InstallMethod,
				Config: map[string]any{
					"options": map[string]any{
						"command":           app.InstallCommand,
						"uninstall_command": app.UninstallCommand,
					},
				},
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:docker", string(definition))).To(Succeed())
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetArgs(append([]string{"--app", "Docker", "--force"}, flags...))
		err = cmd.ExecuteContext(ctx)
		if uninstallFails || cleanupFails || len(flags) > 1 {
			Expect(err).To(HaveOccurred())
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(calls).To(Equal(expectedCalls))
		if expectedCalls > 0 {
			Expect(cleanedDirs).To(Equal([]string{"/var/lib/docker", "/var/lib/containerd"}))
		}
		if !uninstallFails && len(flags) <= 1 {
			_, err := repo.GetApp("Docker")
			Expect(err).To(HaveOccurred())
			definition, err := repo.Get("installed-app-definition:docker")
			Expect(err).NotTo(HaveOccurred())
			Expect(definition).To(BeEmpty())
			// Declared but untracked user configuration survives uninstall.
			Expect(configPath).To(BeAnExistingFile())
		} else {
			Expect(configPath).To(BeAnExistingFile())
		}
	},
		Entry("default preserves data", []string{}, false, false, 0),
		Entry("opt-in removes data", []string{"--remove-docker-data"}, false, false, 1),
		Entry("failed uninstall preserves data", []string{"--remove-docker-data"}, true, false, 0),
		Entry("cleanup failures reach caller", []string{"--remove-docker-data"}, false, true, 1),
		Entry("keep-data conflicts with removal", []string{"--remove-docker-data", "--keep-data"}, false, false, 0),
	)

	DescribeTable("keeps Docker data while a Docker engine is still on PATH", func(binary string) {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, binary), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		useRecordingInstaller(&recordingInstaller{uninstallErrors: map[string]error{}})
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(context.Context, []string) error {
			Fail("Docker data cleanup must not run while " + binary + " is installed")
			return nil
		}))
		// A definition saved by an older DevEx keeps its older uninstall command.
		saved := "package-manager-docker@0.1.9 remove-engine"
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "plugin", UninstallCommand: saved})).To(Succeed())
		definition, err := json.Marshal(types.CrossPlatformApp{
			Name: "Docker",
			Install: []types.InstallOption{{
				Provider: "plugin",
				Config:   map[string]any{"options": map[string]any{"uninstall_command": saved}},
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:docker", string(definition))).To(Succeed())

		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetArgs([]string{"--app", "Docker", "--force", "--remove-docker-data"})
		err = cmd.ExecuteContext(context.Background())

		Expect(err).To(MatchError(And(ContainSubstring("Docker data was kept"), ContainSubstring(filepath.Join(bin, binary)), ContainSubstring("/var/lib/containerd too if nothing else uses containerd"))))
	}, Entry("docker.io's CLI", "docker"), Entry("a daemon without the CLI", "dockerd"))

	It("reports kept Docker data when structured apt uninstall reports all-absent while another Docker engine remains", func() {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}))
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)

		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("Docker")).To(Succeed())
		recorder := &recordingProviderItemInstaller{
			uninstallResp: sdk.Response{Results: []sdk.Result{{
				Item:   "Docker",
				Status: sdk.StatusNotInstalled,
			}}},
		}
		DeferCleanup(commands.SetUninstallInstallerForTest(func(_ context.Context, method string) types.BaseInstaller {
			if method == "apt" {
				return recorder
			}
			return nil
		}))
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(context.Context, []string) error {
			Fail("Docker data cleanup must not run while docker is still installed")
			return nil
		}))

		settings := config.CrossPlatformSettings{
			HomeDir:              homeDir,
			ApplicationOverrides: []types.CrossPlatformApp{docker},
		}
		cmd := commands.NewUninstallCmd(repo, settings)
		cmd.SetArgs([]string{"--app", "Docker", "--force", "--remove-docker-data"})
		err := cmd.ExecuteContext(context.Background())

		Expect(recorder.uninstallCalls).To(Equal(1))
		Expect(err).To(MatchError(And(ContainSubstring("Docker data was kept"), ContainSubstring(filepath.Join(bin, "docker")))))
	})

	DescribeTable("keeps /var/lib/containerd while containerd remains", func(setupBin func(bin string) string, cleanupErr error) {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		bin := GinkgoT().TempDir()
		expectedReason := setupBin(bin)
		GinkgoT().Setenv("PATH", bin)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		dockerOpt, hasDockerOpt := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(hasDockerOpt).To(BeTrue())
		useRecordingInstaller(&recordingInstaller{uninstallErrors: map[string]error{}})
		calls := 0
		var cleanedDirs []string
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(_ context.Context, dirs []string) error {
			calls++
			cleanedDirs = append([]string(nil), dirs...)
			return cleanupErr
		}))
		app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "apt", InstallCommand: dockerOpt.InstallCommand(), UninstallCommand: dockerOpt.UninstallCommand()}
		Expect(repo.SaveApp(app)).To(Succeed())
		definition, err := json.Marshal(types.CrossPlatformApp{
			Name: "Docker",
			Install: []types.InstallOption{{
				Provider: app.InstallMethod,
				Config: map[string]any{
					"options": map[string]any{
						"command":           app.InstallCommand,
						"uninstall_command": app.UninstallCommand,
					},
				},
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:docker", string(definition))).To(Succeed())

		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "Docker", "--force", "--remove-docker-data"})
		err = cmd.ExecuteContext(context.Background())
		if cleanupErr == nil {
			Expect(err).NotTo(HaveOccurred())
		} else {
			// The retry hint must not name the directory that was kept.
			Expect(err).To(MatchError(And(
				ContainSubstring("retry with sudo rm -rf -- /var/lib/docker"),
				Not(ContainSubstring("/var/lib/containerd")),
			)))
		}

		Expect(calls).To(Equal(1))
		Expect(cleanedDirs).To(Equal([]string{"/var/lib/docker"}))
		Expect(out.String()).To(ContainSubstring("/var/lib/containerd was kept"))
		Expect(out.String()).To(ContainSubstring(expectedReason))
		Expect(out.String()).To(ContainSubstring("sudo rm -rf -- /var/lib/containerd"))
		_, err = repo.GetApp("Docker")
		Expect(err).To(HaveOccurred())
		savedDef, err := repo.Get("installed-app-definition:docker")
		Expect(err).NotTo(HaveOccurred())
		Expect(savedDef).To(BeEmpty())
	},
		Entry("containerd binary on PATH", func(bin string) string {
			p := filepath.Join(bin, "containerd")
			Expect(os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
			return p + " is still installed"
		}, nil),
		Entry("containerd.service still active", func(bin string) string {
			script := "#!/bin/sh\n[ \"$*\" = \"is-active --quiet containerd.service\" ]\n"
			Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o755)).To(Succeed())
			return "containerd.service is still running"
		}, nil),
		Entry("cleanup of /var/lib/docker fails", func(bin string) string {
			p := filepath.Join(bin, "containerd")
			Expect(os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
			return p + " is still installed"
		}, fmt.Errorf("permission denied")),
	)

	It("warns when Docker data removal does not apply to the selected application", func() {
		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "example"}, InstallMethod: "apt", InstallCommand: "example"})).To(Succeed())
		useRecordingInstaller(&recordingInstaller{})
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(context.Context, []string) error {
			Fail("Docker data cleanup must not run for another application")
			return nil
		}))
		var warnings bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetErr(&warnings)
		cmd.SetArgs([]string{"--app", "example", "--force", "--remove-docker-data"})
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		Expect(warnings.String()).To(ContainSubstring("--remove-docker-data has no effect"))
	})

	It("previews Docker data removal without running cleanup", func() {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		repo := mocks.NewMockRepository()
		dockerOpt, hasDockerOpt := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(hasDockerOpt).To(BeTrue())
		definition, err := json.Marshal(types.CrossPlatformApp{
			Name: "Docker",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"options": map[string]any{
						"command":           dockerOpt.InstallCommand(),
						"uninstall_command": dockerOpt.UninstallCommand(),
					},
				},
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "apt"})).To(Succeed())
		Expect(repo.Set("installed-app-definition:docker", string(definition))).To(Succeed())
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(context.Context, []string) error {
			Fail("Docker data cleanup must not run during a preview")
			return nil
		}))
		viper.Set("dry-run", true)
		DeferCleanup(viper.Set, "dry-run", false)
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "Docker", "--remove-docker-data"})
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would permanently delete Docker data in /var/lib/docker and /var/lib/containerd (/var/lib/containerd is kept if containerd is still installed or running after the uninstall)"))
	})

})
