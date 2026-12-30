package installers

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Catalog package arguments", func() {
	It("names the container of a docker command that only bash can run (#1524)", func() {
		command := "docker run -d --name web -v ~/data:/data app:1 ls *.txt"
		packages, err := catalogPackageArguments("docker", command)
		Expect(err).NotTo(HaveOccurred())
		Expect(packages).To(Equal([]string{"--name=web", "app:1"}))
		packages, options, err := (&PluginBasedInstaller{method: "docker"}).resolveOperationPackages(command)
		Expect(err).NotTo(HaveOccurred())
		Expect(packages).To(Equal([]string{"app:1"}))
		Expect(options).To(Equal([]string{"--name=web"}))
	})

	DescribeTable("uses the same identifiers for install, remove and discovery",
		func(method, command string, want []string) {
			DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{Name: "cargo", CatalogKnown: true, Catalog: sdk.CatalogPolicy{Flags: []string{"--locked"}}}))
			DeferCleanup(SetProviderPluginInfoForTesting(testhelper.FirstPartyBatchManifests()))
			packages, err := catalogPackageArguments(method, command)
			Expect(err).NotTo(HaveOccurred())
			Expect(packages).To(Equal(want))

			type ctxKey struct{}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "caller"))
			defer cancel()
			executor := &recordingPluginExecutor{}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: ctx}
			Expect(installer.Install(command, nil)).To(Succeed())
			request, resolveErr := types.ResolvePackageInstall(method, command, nil, nil)
			Expect(resolveErr).NotTo(HaveOccurred())
			expectedInstallReq, buildErr := buildPackageRequest(sdk.CommandInstall, request.Packages, request.Options, request.Command...)
			Expect(buildErr).NotTo(HaveOccurred())
			Expect(executor.req).To(Equal(expectedInstallReq))

			Expect(installer.Uninstall(command, nil)).To(Succeed())
			var wantPackages, wantOptions []string
			for _, token := range want {
				if strings.HasPrefix(token, "-") {
					wantOptions = append(wantOptions, token)
				} else {
					wantPackages = append(wantPackages, token)
				}
			}
			expectedUninstallReq, buildErr := buildPackageRequest(sdk.CommandUninstall, wantPackages, wantOptions)
			Expect(buildErr).NotTo(HaveOccurred())
			Expect(executor.req).To(Equal(expectedUninstallReq))

			_, firstParty := providers.Lookup(method)
			if !firstParty {
				DeferCleanup(SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{method: {}}))
			}
			installed, err := installer.IsInstalled(command)
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(BeTrue())
			if firstParty {
				expectedProbeReq, probeErr := buildPackageRequest(sdk.CommandIsInstalled, wantPackages, wantOptions)
				Expect(probeErr).NotTo(HaveOccurred())
				Expect(executor.req).To(Equal(expectedProbeReq))
			} else {
				// List-only methods skip the installed probe; the last call is the removal.
				Expect(executor.req).To(Equal(expectedUninstallReq))
			}
			Expect(executor.name).To(Equal("package-manager-" + method))
			Expect(executor.ctx.Value(ctxKey{})).To(Equal("caller"))
			if firstParty {
				_, hasDeadline := executor.ctx.Deadline()
				Expect(hasDeadline).To(BeTrue())
			}
		},
		Entry("plain package", "apt", "git", []string{"git"}),
		Entry("multiple packages", "apt", "sqlite3 libsqlite3-0", []string{"sqlite3", "libsqlite3-0"}),
		Entry("whitespace", "apt", "  git\t curl  ", []string{"git", "curl"}),
		Entry("leading and trailing flags", "snap", "--edge nvim --classic", []string{"nvim"}),
		Entry("cargo flag", "cargo", "zoxide --locked", []string{"zoxide"}),
		Entry("package group", "dnf", "@development-tools pkg-config", []string{"@development-tools", "pkg-config"}),
		Entry("zypper package", "zypper", "git", []string{"git"}),
		Entry("zypper pattern", "zypper", "-t pattern devel_basis", []string{"--type=pattern", "devel_basis"}),
		Entry("zypper pattern long option", "zypper", "zypper install --type=pattern devel_C_C++", []string{"--type=pattern", "devel_C_C++"}),
		Entry("versioned tool", "mise", "node@lts", []string{"node@lts"}),
		Entry("mise aqua backend spec", "mise", "aqua:aaif-goose/goose@latest", []string{"aqua:aaif-goose/goose@latest"}),
		Entry("mise scoped npm backend spec", "mise", "npm:@google/gemini-cli@1.2.3", []string{"npm:@google/gemini-cli@1.2.3"}),
		Entry("mise pipx backend spec with option", "mise", "pipx:aider-chat[python=3.12]@latest", []string{"pipx:aider-chat[python=3.12]@latest"}),
		Entry("named container", "docker", "docker run -d --name postgres16 -e POSTGRES_HOST_AUTH_METHOD=trust postgres:16", []string{"--name=postgres16", "postgres:16"}),
		Entry("container with a command", "docker", "docker run -d --name web app:1 serve --port 80", []string{"--name=web", "app:1"}),
		Entry("container tag", "docker", "mysql:8.4", []string{"mysql:8.4"}),
		Entry("qualified package", "emerge", "app-editors/neovim", []string{"app-editors/neovim"}),
		Entry("App Store app ID", "mas", "497799835", []string{"497799835"}),
		Entry("App Store command", "mas", "mas install 497799835", []string{"497799835"}),
		Entry("brew tap", "brew", "jesseduffield/lazydocker/lazydocker", []string{"jesseduffield/lazydocker/lazydocker"}),
		Entry("Windows identifier", "winget", "GitHub.cli", []string{"GitHub.cli"}),
		Entry("winget machine scope", "winget", "Docker.DockerDesktop --scope machine", []string{"--scope=machine", "Docker.DockerDesktop"}),
		Entry("winget command with scope", "winget", "winget install --scope=user Git.Git", []string{"--scope=user", "Git.Git"}),
		Entry("Microsoft Store identifier", "winget", "9NBLGGH4NNS1", []string{"9NBLGGH4NNS1"}),
		Entry("flake reference", "nixflake", "github:ghostty-org/ghostty", []string{"github:ghostty-org/ghostty"}),
		Entry("Go module", "go", "github.com/jesseduffield/lazydocker@latest", []string{"github.com/jesseduffield/lazydocker@latest"}),
		Entry("separate version", "asdf", "lazydocker latest", []string{"lazydocker", "latest"}),
		Entry("AppImage filename", "appimage", "Ghostty.AppImage", []string{"Ghostty.AppImage"}),
		Entry("DEB filename", "deb", "ulauncher_5.15.7_all.deb", []string{"ulauncher_5.15.7_all.deb"}),
		Entry("DEB URL", "deb", "https://proton.me/download/mail/linux/1.2.4/ProtonMail-desktop-beta.deb", []string{"https://proton.me/download/mail/linux/1.2.4/ProtonMail-desktop-beta.deb"}),
		Entry("local DEB command", "deb", "sudo apt install ./ProtonMail-desktop-beta.deb", []string{"./ProtonMail-desktop-beta.deb"}),
		Entry("APT manager command", "apt", "sudo apt-get install -y git curl", []string{"git", "curl"}),
		Entry("legacy command without manager", "apt", "sudo install -y git curl", []string{"git", "curl"}),
		Entry("DEB removal command", "deb", "sudo apt remove proton-pass", []string{"proton-pass"}),
		Entry("Flatpak remote", "flatpak", "flatpak install flathub app.zen_browser.zen", []string{"app.zen_browser.zen"}),
		Entry("Flatpak removal", "flatpak", "flatpak remove app.zen_browser.zen", []string{"app.zen_browser.zen"}),
		Entry("Flatpak uninstall alias", "flatpak", "sudo flatpak uninstall app.zen_browser.zen", []string{"app.zen_browser.zen"}),
		Entry("manager named package", "pip", "pip", []string{"pip"}),
		Entry("sudo named package", "apt", "sudo", []string{"sudo"}),
		Entry("install named package", "apt", "install", []string{"install"}),
		Entry("remove named package", "apt", "remove", []string{"remove"}),
		Entry("reserved names within a package list", "apt", "git apt install remove sudo", []string{"git", "apt", "install", "remove", "sudo"}),
	)

	DescribeTable("extracts identifiers for script-download providers",
		func(method, command string, want []string) {
			DeferCleanup(testhelper.PinFirstPartyProviders())
			packages, err := catalogPackageArguments(method, command)
			Expect(err).NotTo(HaveOccurred())
			Expect(packages).To(Equal(want))
		},
		Entry("quoted single package", "curlpipe", "curlpipe install 'tool'", []string{"tool"}),
		Entry("quoted kind selector", "curlpipe", "tool '--kind=group'", []string{"tool"}),
		Entry("two quoted packages", "curlpipe", "curlpipe install 'tool-a' 'tool-b'", []string{"tool-a", "tool-b"}),
		Entry("sudo removal command", "curlpipe", "sudo curlpipe remove tool", []string{"tool"}),
		Entry("package named after provider", "curlpipe", "curlpipe install 'curlpipe'", []string{"curlpipe"}),
		Entry("lone provider name", "curlpipe", "curlpipe", []string{"curlpipe"}),
		Entry("package named after provider with a carried selector", "curlpipe", "curlpipe '--kind=group'", []string{"curlpipe"}),
		Entry("bare list starting with the provider name", "curlpipe", "curlpipe other", []string{"curlpipe", "other"}),
		Entry("unquoted URL with ampersand", "curlpipe", "https://example.com/install.sh?a=1&b=2", []string{"https://example.com/install.sh?a=1&b=2"}),
	)

	It("queries script-download providers with unquoted package identifiers", func() {
		const method = "customscript"
		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{
			Name:         method,
			CatalogKnown: true,
			Catalog: sdk.CatalogPolicy{
				ScriptDownload: true,
				Selector:       "--kind",
				Values:         []string{"--kind"},
			},
		}))
		DeferCleanup(SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
			method: {
				Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}},
			},
		}))

		expectedReq, err := buildPackageRequest(sdk.CommandIsInstalled, []string{"tool"}, nil)
		Expect(err).NotTo(HaveOccurred())

		for _, app := range []types.AppConfig{
			{
				InstallMethod: method,
				Packages:      []string{"tool"},
			},
			{
				InstallMethod:  method,
				InstallCommand: "tool",
				Options:        []string{"--kind=group"},
			},
		} {
			executor := &recordingPluginExecutor{}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: context.Background()}
			installed, err := installer.IsInstalled(app.PackageQueryCommand())
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(BeTrue())
			Expect(executor.req).To(Equal(expectedReq))
		}
	})

	DescribeTable("rejects shell programs for package managers before executing a plugin",
		func(command string) {
			executor := &recordingPluginExecutor{}
			installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: executor}
			Expect(installer.Install(command, nil)).To(MatchError(ContainSubstring("move shell commands to pre_install or post_install")))
			Expect(installer.Uninstall(command, nil)).To(HaveOccurred())
			installed, err := installer.IsInstalled(command)
			Expect(err).To(HaveOccurred())
			Expect(installed).To(BeFalse())
			Expect(executor.calls).To(Equal(0))
		},
		Entry("download chain", "wget https://example.com/app.deb && sudo apt install ./app.deb"),
		Entry("multiline program", "sudo apt install git\nsudo apt install curl"),
		Entry("pipe", "curl https://example.com/install.sh | bash"),
	)

	It("accepts every package-based option in the catalog and templates", func() {
		checked := 0
		checkOption := func(path string, opt types.InstallOption) {
			method := opt.Provider
			if method == "" || method == "script" || method == "curlpipe" {
				return
			}
			if len(opt.Packages()) > 0 || opt.Provider == types.InstallMethodPlugin {
				req, err := opt.ResolvePackages()
				Expect(err).NotTo(HaveOccurred(), "%s: %s", path, opt.OptionID())
				Expect(req.Packages).NotTo(BeEmpty(), "%s: %s", path, opt.OptionID())
				for _, pkg := range req.Packages {
					Expect(strings.HasPrefix(pkg, "-")).To(BeFalse(), path)
				}
				checked++
			}
			if uninstall := opt.UninstallCommand(); uninstall != "" && method != types.InstallMethodPlugin {
				packages, err := catalogPackageArguments(method, uninstall)
				Expect(err).NotTo(HaveOccurred(), "%s: %s uninstall_command", path, opt.OptionID())
				Expect(packages).NotTo(BeEmpty(), "%s: %s uninstall_command", path, opt.OptionID())
				for _, pkg := range packages {
					Expect(strings.HasPrefix(pkg, "-")).To(BeFalse(), path)
				}
				checked++
			}
		}
		err := filepath.WalkDir("../../config", func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return nil
			}
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			if err := yaml.Unmarshal(data, &app); err == nil && len(app.Install) > 0 {
				for _, opt := range app.Install {
					checkOption(path, opt)
				}
				return nil
			}
			var tpl struct {
				Applications []types.CrossPlatformApp `yaml:"applications"`
			}
			if err := yaml.Unmarshal(data, &tpl); err == nil && len(tpl.Applications) > 0 {
				for _, entryApp := range tpl.Applications {
					for _, opt := range entryApp.Install {
						checkOption(path, opt)
					}
				}
			}
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(checked).To(BeNumerically(">", 500))
	})
})
