package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

func dockerRemoved(name string) sdk.Response {
	return sdk.Response{Results: []sdk.Result{{Status: sdk.StatusRemoved, Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: name}}}}}
}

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
			Expect(opt.SelfUpdating).To(BeFalse(), "Docker Engine has no updater of its own (#781)")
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
		cmd := commands.NewInstallCmdWithPluginProvider(repo, config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{docker}}, nil)
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		viper.Set("dry-run", true)
		DeferCleanup(func() { viper.Set("dry-run", false) })
		cmd.SetArgs([]string{"Docker", "--format", "json"})
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed(), "stdout: %s\nstderr: %s", out.String(), errOut.String())
		Expect(out.String()).To(ContainSubstring(`"channel":"apt"`))
	})

	const (
		dnfUpgrade    = "package-manager-dnf upgrade docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin"
		pacmanUpgrade = "package-manager-pacman upgrade docker docker-buildx docker-compose"
	)
	DescribeTable("hands Docker Engine to the Docker plugin on Fedora, RHEL, and Arch",
		func(distribution string, parents []string, channel, upgrade string) {
			opt, ok := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, DistributionLike: parents, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.ChannelName()).To(Equal(channel))
			Expect(opt.Provider).To(Equal(types.InstallMethodPlugin))
			Expect(opt.InstallCommand()).To(Equal(installers.DockerEnsureInstalledCommand))
			Expect(opt.UninstallCommand()).To(Equal("package-manager-docker@0.1.10 remove-engine"))
			Expect(opt.InstalledBinary()).To(Equal("docker"))
			Expect(opt.SelfUpdating).To(BeFalse(), "Docker Engine has no updater of its own (#781)")
			Expect(opt.UpgradeCommand()).To(Equal(upgrade))
			Expect(opt.Hooks.PreInstall).To(BeEmpty())
			Expect(opt.Hooks.PostInstall).To(BeEmpty())
			Expect(opt.CleanupFiles()).To(BeEmpty())
		},
		Entry("Fedora", "fedora", nil, "dnf", dnfUpgrade),
		Entry("RHEL", "rhel", nil, "dnf-rhel", dnfUpgrade),
		Entry("Arch", "arch", nil, "pacman", pacmanUpgrade),
		Entry("Rocky", "rocky", []string{"rhel", "centos", "fedora"}, "dnf-rhel", dnfUpgrade),
		Entry("AlmaLinux", "almalinux", []string{"rhel", "centos", "fedora"}, "dnf-rhel", dnfUpgrade),
		Entry("Manjaro", "manjaro", []string{"arch"}, "pacman", pacmanUpgrade),
	)

	DescribeTable("installs Docker Desktop from Docker's own verified download",
		func(goos, arch, url, publisher string) {
			opt, ok := docker.SelectedOptionForPlatform(goos, platform.DetectionResult{OS: goos, Architecture: arch})
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal("vendor"))
			Expect(opt.Official).To(BeTrue())
			Expect(opt.SystemRequirements.DockerDesktop).To(BeTrue())
			Expect(opt.DownloadURL()).To(Equal("https://desktop.docker.com/" + url))
			Expect(opt.Config).To(HaveKeyWithValue("publisher", publisher))
			Expect(opt.Config).To(HaveKeyWithValue("verification", And(
				HaveKeyWithValue("policy", "required"),
				HaveKeyWithValue("checksum_url", "https://desktop.docker.com/"+path.Dir(url)+"/checksums.txt"),
			)))
		},
		Entry("Apple silicon", "darwin", "arm64", "mac/main/arm64/Docker.dmg", "9BNSXJN65R"),
		Entry("Intel Mac", "darwin", "amd64", "mac/main/amd64/Docker.dmg", "9BNSXJN65R"),
		Entry("Windows", "windows", "amd64", "win/main/amd64/Docker%20Desktop%20Installer.exe", "Docker Inc"),
		Entry("Windows on Arm", "windows", "arm64", "win/main/arm64/Docker%20Desktop%20Installer.exe", "Docker Inc"),
	)

	DescribeTable("keeps Docker Desktop from a package manager selectable, but not as Docker's own channel",
		func(goos, provider, key string, value any) {
			detected := platform.DetectionResult{OS: goos, Architecture: "amd64"}
			DeferCleanup(types.PinCatalogOSForTesting(goos))
			DeferCleanup(types.PinCatalogPlatformForTesting(detected))
			app, err := docker.WithChannel(provider)
			Expect(err).NotTo(HaveOccurred())
			opt := app.SelectedOption()
			Expect(opt.Provider).To(Equal(provider))
			Expect(opt.Official).To(BeFalse())
			Expect(opt.SystemRequirements.DockerDesktop).To(BeTrue())
			Expect(opt.Config).To(HaveKeyWithValue(key, value))
		},
		Entry("Homebrew", "darwin", "brew", "cask", true),
		Entry("winget", "windows", "winget", "leave_terms", true),
	)

	DescribeTable("gives Docker's installer the chosen backend, and plans what it needs as its own item (#1740)",
		func(channel, backend, scope string, arguments []any, needs []string) {
			DeferCleanup(types.PinCatalogOSForTesting("windows"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
			app, err := docker.WithChannel(channel)
			Expect(err).NotTo(HaveOccurred())
			app.Backend = backend
			opt := app.SelectedOption()
			Expect(opt.Scope).To(Equal(scope))
			Expect(opt.DependsOn).To(Equal(needs))
			if channel == "winget" {
				passed, _ := opt.Config["backend"].(string)
				Expect(passed).To(Equal(arguments[0]))
				own := types.CrossPlatformApp{Name: "Docker", Backend: backend, Install: []types.InstallOption{{Provider: "winget", Config: map[string]any{"backend": "hyper-v"}}}}
				own.Install[0].SystemRequirements.DockerDesktop = true
				passed, _ = own.SelectedOption().Config["backend"].(string)
				Expect(passed).To(Equal(arguments[0]), "an entry of the user's own")
				return
			}
			Expect(opt.Config["install_args"]).To(Equal(arguments))
			upgrade := opt.Config["upgrade_args"].([]any)
			Expect(upgrade).NotTo(ContainElement(HavePrefix("--backend")), "an upgrade keeps the backend")
			Expect(slices.Contains(upgrade, any("--user"))).To(Equal(scope == "user"))
			app.Backend = ""
			Expect(app.SelectedOption().Config["install_args"]).To(ContainElement("--backend=wsl-2"), "the catalog entry stays as it is")
			own := types.CrossPlatformApp{Name: "Docker", Backend: backend, Install: []types.InstallOption{{Provider: "vendor", Config: map[string]any{"install_args": []any{"install"}, "upgrade_args": []any{"install"}}}}}
			own.Install[0].SystemRequirements.DockerDesktop = true
			Expect(own.SelectedOption().Config).To(Equal(map[string]any{"install_args": []any{"install", "--backend=" + backend}, "upgrade_args": []any{"install"}}), "an entry of the user's own")
		},
		Entry("Docker VMM", "vendor", types.BackendDockerVMM, "user", []any{"install", "--quiet", "--user", "--backend=docker-vmm"}, []string{"Windows Hypervisor Platform"}),
		Entry("WSL 2", "vendor", types.BackendWSL2, "user", []any{"install", "--quiet", "--user", "--backend=wsl-2"}, []string{"WSL"}),
		Entry("Hyper-V, for all users only", "vendor", types.BackendHyperV, "system", []any{"install", "--quiet", "--backend=hyper-v"}, nil),
		Entry("winget with Docker VMM", "winget", types.BackendDockerVMM, "", []any{"docker-vmm"}, nil),
		Entry("winget with WSL 2, its default", "winget", types.BackendWSL2, "", []any{""}, []string{"WSL"}),
	)

	It("leaves Docker's terms to the user in every install option", func() {
		for _, opt := range docker.Install {
			data, err := yaml.Marshal(opt.Config)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).NotTo(ContainSubstring("accept"), opt.OptionID())
		}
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
		// CI runners have Docker on PATH and a live Docker socket; this table runs with no engine or active containerd left.
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n[ \"$1\" = show ] || exit 3\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		emptyUnixTable := filepath.Join(GinkgoT().TempDir(), "unix")
		Expect(os.WriteFile(emptyUnixTable, nil, 0o600)).To(Succeed())
		DeferCleanup(commands.SetProcNetUnixPathForTest(emptyUnixTable))
		repo := mocks.NewMockRepository()
		dockerOpt, hasDockerOpt := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(hasDockerOpt).To(BeTrue())
		installer := &recordingInstaller{response: dockerRemoved("containerd.io docker-ce"), uninstallErrors: map[string]error{}}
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

	type dockerEngineCheckCase struct {
		pathBinary      string
		unitBinaryExist bool
		systemctlLines  []string
		unixTable       string
		noUnixTable     bool
		wantDeleted     bool
		wantErrContains string
	}
	const procNetUnixHeader = "Num       RefCount Protocol Flags    Type St Inode Path\n"

	DescribeTable("keeps Docker data while a Docker engine remains after uninstall", func(tc dockerEngineCheckCase) {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		bin := GinkgoT().TempDir()
		outsideBin := filepath.Join(GinkgoT().TempDir(), "dockerd")
		if tc.pathBinary != "" {
			Expect(os.WriteFile(filepath.Join(bin, tc.pathBinary), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		}
		if tc.unitBinaryExist {
			Expect(os.WriteFile(outsideBin, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		}
		if tc.systemctlLines != nil {
			var script strings.Builder
			script.WriteString("#!/bin/sh\n")
			for _, line := range tc.systemctlLines {
				resolved := strings.ReplaceAll(line, "{bin}", outsideBin)
				script.WriteString("printf '%s\\n' '" + resolved + "'\n")
			}
			Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script.String()), 0o755)).To(Succeed())
		}
		GinkgoT().Setenv("PATH", bin)
		unixTablePath := filepath.Join(GinkgoT().TempDir(), "unix")
		if !tc.noUnixTable {
			Expect(os.WriteFile(unixTablePath, []byte(tc.unixTable), 0o600)).To(Succeed())
		}
		DeferCleanup(commands.SetProcNetUnixPathForTest(unixTablePath))
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		useRecordingInstaller(&recordingInstaller{response: dockerRemoved("containerd.io docker-ce"), uninstallErrors: map[string]error{}})
		cleanupCalls := 0
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(context.Context, []string) error {
			cleanupCalls++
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

		if tc.wantDeleted {
			Expect(err).NotTo(HaveOccurred())
			Expect(cleanupCalls).To(Equal(1))
			return
		}
		Expect(cleanupCalls).To(Equal(0))
		expectedTarget := tc.wantErrContains
		if tc.pathBinary != "" {
			expectedTarget = strings.ReplaceAll(expectedTarget, "{bin}", filepath.Join(bin, tc.pathBinary))
		} else {
			expectedTarget = strings.ReplaceAll(expectedTarget, "{bin}", outsideBin)
		}
		Expect(err).To(MatchError(And(ContainSubstring("Docker data was kept"), ContainSubstring(expectedTarget), ContainSubstring("/var/lib/containerd too if nothing else uses containerd"))))
	},
		Entry("docker.io's CLI on PATH", dockerEngineCheckCase{
			pathBinary:      "docker",
			wantErrContains: "{bin}",
		}),
		Entry("a daemon without the CLI on PATH", dockerEngineCheckCase{
			pathBinary:      "dockerd",
			wantErrContains: "{bin}",
		}),
		Entry("active docker.service with binary outside PATH", dockerEngineCheckCase{
			unitBinaryExist: true,
			systemctlLines: []string{
				"ActiveState=active",
				"ExecStart={ path={bin} ; argv[]={bin} -H fd:// ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }",
				"",
				"ActiveState=active",
			},
			wantErrContains: "{bin}",
		}),
		Entry("inactive docker.service with binary outside PATH", dockerEngineCheckCase{
			unitBinaryExist: true,
			systemctlLines: []string{
				"ActiveState=inactive",
				"ExecStart={ path={bin} ; argv[]={bin} -H fd:// ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }",
				"",
				"ActiveState=inactive",
			},
			wantErrContains: "{bin}",
		}),
		Entry("active docker.service with deleted binary and listening socket (Arch leftover)", dockerEngineCheckCase{
			unitBinaryExist: false,
			systemctlLines: []string{
				"ActiveState=active",
				"ExecStart={ path={bin} ; argv[]={bin} -H fd:// ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }",
				"",
				"ActiveState=active",
			},
			unixTable:   procNetUnixHeader + "0000000000000000: 00000002 00000000 00010000 0001 01 12345 /run/docker.sock\n",
			wantDeleted: true,
		}),
		Entry("inactive units with listener on /run/docker.sock", dockerEngineCheckCase{
			systemctlLines: []string{
				"ActiveState=inactive",
				"",
				"ActiveState=inactive",
			},
			unixTable:       procNetUnixHeader + "0000000000000000: 00000002 00000000 00010000 0001 01 12345 /run/docker.sock\n",
			wantErrContains: "/run/docker.sock",
		}),
		Entry("inactive units with non-listening /run/docker.sock", dockerEngineCheckCase{
			systemctlLines: []string{
				"ActiveState=inactive",
				"",
				"ActiveState=inactive",
			},
			unixTable:   procNetUnixHeader + "0000000000000000: 00000003 00000000 00000000 0001 03 12345 /run/docker.sock\n",
			wantDeleted: true,
		}),
		Entry("no systemctl on PATH with listener on /var/run/docker.sock", dockerEngineCheckCase{
			unixTable:       procNetUnixHeader + "0000000000000000: 00000002 00000000 00010000 0001 01 12345 /var/run/docker.sock\n",
			wantErrContains: "/var/run/docker.sock",
		}),
		Entry("unreadable socket table", dockerEngineCheckCase{
			noUnixTable:     true,
			wantErrContains: "the Docker socket could not be checked",
		}),
	)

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
		// CI runners have a live Docker socket.
		emptyUnixTable := filepath.Join(GinkgoT().TempDir(), "unix")
		Expect(os.WriteFile(emptyUnixTable, nil, 0o600)).To(Succeed())
		DeferCleanup(commands.SetProcNetUnixPathForTest(emptyUnixTable))
		GinkgoT().Setenv("PATH", bin)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		dockerOpt, hasDockerOpt := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(hasDockerOpt).To(BeTrue())
		useRecordingInstaller(&recordingInstaller{response: dockerRemoved("containerd.io docker-ce"), uninstallErrors: map[string]error{}})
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
			script := "#!/bin/sh\n[ \"$1\" = show ] || [ \"$*\" = \"is-active --quiet containerd.service\" ]\n"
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

	DescribeTable("keeps Docker Desktop on Windows while its uninstaller would delete data", func(method, folder string, agreed bool) {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		local := GinkgoT().TempDir()
		GinkgoT().Setenv("LOCALAPPDATA", local)
		GinkgoT().Setenv("ProgramData", local)
		GinkgoT().Setenv("APPDATA", local)
		if folder != "" {
			Expect(os.MkdirAll(filepath.Join(local, "Docker", folder), 0o700)).To(Succeed())
		}
		repo := mocks.NewMockRepository()
		Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: method, InstallCommand: "Docker"})).To(Succeed())
		useRecordingInstaller(&recordingInstaller{})
		var out, warnings bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetErr(&warnings)
		viper.Set("dry-run", true)
		DeferCleanup(func() { viper.Set("dry-run", false) })
		args := []string{"--app", "Docker"}
		if agreed {
			args = append(args, "--remove-docker-data")
		}
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(context.Background())
		refused := folder != "" && !agreed
		if refused {
			Expect(err).To(MatchError(ContainSubstring("add --remove-docker-data")))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(strings.Contains(out.String(), "Would not remove Docker: ")).To(Equal(refused), out.String())
		Expect(warnings.String()).NotTo(ContainSubstring("has no effect"))
	},
		Entry("Docker VMM", "vendor", "vm-data", false),
		Entry("WSL 2", "vendor", "wsl", false),
		Entry("from winget", "winget", "vm-data", false),
		Entry("after agreeing", "vendor", "vm-data", true),
		Entry("without data", "vendor", "", false),
	)

	DescribeTable("requires evidence of Docker Engine removal", func(method, present string, resp sdk.Response, wantCleanup bool) {
		if runtime.GOOS != "linux" {
			Skip("Linux Docker Engine data")
		}
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n[ \"$1\" = show ]\n"), 0755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		unix := filepath.Join(bin, "unix")
		Expect(os.WriteFile(unix, nil, 0600)).To(Succeed())
		DeferCleanup(commands.SetProcNetUnixPathForTest(unix))
		repo := mocks.NewMockRepository()
		app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: method, UninstallCommand: "package-manager-docker remove-engine"}
		if strings.HasPrefix(method, "package-manager-") {
			app.InstallMethod, app.UninstallCommand = "plugin", method
		}
		pkgs := []string{"containerd.io", "docker-ce"}
		if strings.HasPrefix(present, "docker-ce:") {
			pkgs[1] = present
		}
		recorder := &recordingProviderItemInstaller{installedPackage: present, uninstallResp: resp}
		if present != "" {
			app.ProviderConfig = map[string]any{"packages": pkgs}
			DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return recorder }))
		} else {
			useRecordingInstaller(&recordingInstaller{response: resp})
		}
		Expect(repo.SaveApp(app)).To(Succeed())
		cleaned := false
		DeferCleanup(commands.SetDockerDataRemovalForTest(func(context.Context, []string) error { cleaned = true; return nil }))
		var out bytes.Buffer
		cmd := commands.NewUninstallCmd(repo, config.CrossPlatformSettings{})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--app", "Docker", "--remove-docker-data", "--force"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(cleaned).To(Equal(wantCleanup))
		if present != "" {
			Expect(recorder.probedPackages).To(Equal(pkgs))
		}
		if !wantCleanup {
			Expect(out.String()).To(And(ContainSubstring("Docker data was kept"), ContainSubstring("sudo rm -rf -- /var/lib/docker"), ContainSubstring("/var/lib/containerd")))
		}
		if len(resp.Results) > 0 && resp.Results[0].Status == sdk.StatusNotInstalled {
			Expect(out.String()).To(ContainSubstring("Package already absent"))
		}
		_, err := repo.GetApp("Docker")
		Expect(err).To(HaveOccurred())
	},
		Entry("plugin reports absent", "plugin", "", sdk.Response{Results: []sdk.Result{{Status: sdk.StatusNotInstalled}}}, false),
		Entry("no response", "plugin", "", sdk.Response{}, false),
		Entry("a planned change", "plugin", "", sdk.Response{Results: []sdk.Result{{Status: sdk.StatusPlanned, Changes: []sdk.Change{{Kind: "package", Action: "remove", Name: "docker"}}}}}, false),
		Entry("a skipped package", "plugin", "", sdk.Response{Results: []sdk.Result{{Status: sdk.StatusRemoved, Changes: []sdk.Change{{Kind: "package", Action: "skipped", Name: "docker"}}}}}, false),
		Entry("containerd alone", "plugin", "", dockerRemoved("containerd.io"), false),
		Entry("add-ons alone", "plugin", "", dockerRemoved("docker-buildx-plugin docker-ce-cli docker-compose-plugin"), false),
		Entry("another provider's docker package", "npm", "", dockerRemoved("docker"), false),
		Entry("another plugin's docker package", "package-manager-npm uninstall docker", "", dockerRemoved("docker"), false),
		Entry("a plugin with a similar name", "package-manager-docker-tools remove-engine", "", dockerRemoved("docker"), false),
		Entry("package-manager-docker removes Docker", "package-manager-docker@0.1.10 remove-engine", "", dockerRemoved("docker docker-compose"), true),
		Entry("source cleanup alone", "apt", "absent", sdk.Response{Results: []sdk.Result{{Status: sdk.StatusRemoved, Changes: []sdk.Change{{Kind: "apt-source", Action: "removed", Name: "docker"}, {Kind: "apt-keyring", Action: "removed", Name: "docker"}}}}}, false),
		Entry("apt over-reports Docker", "apt", "containerd.io", dockerRemoved("containerd.io docker-ce"), false),
		Entry("apt removes Docker", "apt", "docker-ce", dockerRemoved("docker-ce"), true),
		Entry("apt removes Docker for a named architecture", "apt", "docker-ce:amd64", dockerRemoved("docker-ce:amd64"), true),
	)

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
		Expect(out.String()).To(ContainSubstring("Would permanently delete Docker data in /var/lib/docker and /var/lib/containerd if a Docker Engine package is removed (/var/lib/containerd is kept if containerd is still installed or running after the uninstall)"))
	})

	DescribeTable("declares conflicting distro packages on both Debian and Ubuntu apt options (#778)",
		func(distribution string) {
			opt, ok := docker.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal("apt"))
			Expect(opt.SystemRequirements.ConflictingPackages).To(Equal([]string{
				"docker.io", "docker-cli", "docker-compose", "docker-compose-v2",
				"docker-buildx", "podman-docker", "containerd", "runc",
			}))
		},
		Entry("Ubuntu", "ubuntu"),
		Entry("Debian", "debian"),
	)

	It("sends no APT source setup or install request when a conflicting package is installed (#778)", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fake dpkg-query")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64",
		}))
		DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return false, true }))
		DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return false }))

		sdktest.NewRecorder(GinkgoT())
		bin := GinkgoT().TempDir()
		script := "#!/bin/sh\n" +
			"if [ \"$3\" = containerd ] || [ \"$3\" = runc ]; then echo installed; exit 0; fi\n" +
			"echo \"dpkg-query: no packages found matching $3\" >&2; exit 1\n"
		Expect(os.WriteFile(filepath.Join(bin, "dpkg-query"), []byte(script), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+":"+os.Getenv("PATH")+":/usr/bin:/bin")

		var providerCalls []sdk.Request
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			providerCalls = append(providerCalls, req)
			return sdk.Response{}, nil
		}))
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)

		batch, err := tui.PreparePackageBatch(context.Background(), []types.CrossPlatformApp{docker}, mocks.NewMockRepository(), config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).NotTo(HaveKey("Docker"))
		Expect(batch.Preinstalled).NotTo(HaveKey("Docker"))
		for _, call := range providerCalls {
			Expect(call.Command).NotTo(Equal("add-repository"))
			Expect(call.Command).NotTo(Equal(sdk.CommandInstall))
		}
	})

})
