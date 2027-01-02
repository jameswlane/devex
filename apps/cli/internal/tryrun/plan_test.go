package tryrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestTryRun(t *testing.T) {
	testhelper.ResolveTempDir()
	testhelper.GuardProfile(t)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Try Suite")
}

var _ = BeforeEach(func() {
	testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
	GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", GinkgoT().TempDir())
	GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "https://registry.example.org")
	previous := security.SystemOrgPolicyPath
	security.SystemOrgPolicyPath = filepath.Join(GinkgoT().TempDir(), "policy.yaml")
	DeferCleanup(func() { security.SystemOrgPolicyPath = previous })
	DeferCleanup(testhelper.PinFirstPartyProviders())
	DeferCleanup(types.PinCatalogOSForTesting("linux"))
	DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Libc: "glibc"}))
})

func app(name, provider string) types.CrossPlatformApp {
	return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: provider, Platforms: []string{"linux"}, Config: types.ProviderConfig([]string{name}, nil)}}}
}

type schemas struct{}

type noSchemas struct{}

func (noSchemas) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata { return nil }
func (noSchemas) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	return sdk.Response{}, errors.New("not installed")
}

func (schemas) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{"package-manager-apt": {PluginInfo: sdk.PluginInfo{Version: "1.0.0"}}}
}
func (schemas) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	return sdk.Response{Results: []sdk.Result{{Data: json.RawMessage(`{"properties":{"settings":{"type":"object","properties":{"account":{"x-devex-secret":true}}},"item":{"type":"object","properties":{"custom":{"x-devex-secret":true}}}}}`)}}}, nil
}

var _ = Describe("reference plan", func() {
	var selection agentapi.SelectionResult
	var local setup.LocalSetup
	build := func(ctx context.Context, apps ...types.CrossPlatformApp) Plan {
		selection.Apps = apps
		p, err := Build(ctx, trybox.Image{}, selection, local, pluginschema.NewReadOnlyStore(selection.Settings.HomeDir, schemas{}), nil)
		Expect(err).NotTo(HaveOccurred())
		return p
	}
	BeforeEach(func() {
		selection = agentapi.SelectionResult{Settings: config.CrossPlatformSettings{HomeDir: os.Getenv("HOME")}}
		local = setup.LocalSetup{}
	})
	It("checks organization policy before filtering unsupported providers", func(ctx SpecContext) {
		Expect(os.WriteFile(security.SystemOrgPolicyPath, []byte("version: '1'\napplications:\n  deny: [pg]\n"), 0600)).To(Succeed())
		selection.Apps = []types.CrossPlatformApp{app("pg", "docker")}
		_, err := Build(ctx, trybox.Image{}, selection, local, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("organization policy denied installation")))
	})
	It("removes containers, Docker itself, Snap, Flatpak and transitive dependents", func(ctx SpecContext) {
		d := app("Docker", "apt")
		d.Verify.Binary = "docker"
		a, b := app("a", "apt"), app("b", "apt")
		a.DependsOn = []string{"b"}
		b.DependsOn = []string{"pg"}
		p := build(ctx, a, b, app("pg", "docker"), app("one", "snap"), app("two", "flatpak"), d)
		Expect(p.Spec.Apps).To(BeEmpty())
		Expect(p.Spec.Steps[0].Skip).To(ContainSubstring("requires b"))
		Expect(p.Spec.Steps[1].Skip).To(ContainSubstring("requires pg"))
		Expect(p.Spec.Steps[5].Skip).To(ContainSubstring("daemon"))
	})
	It("runs the program but leaves out systemd, shell changes and subsequent shell steps", func(ctx SpecContext) {
		a := app("test", "apt")
		a.Hooks.PostInstall = []types.InstallCommand{{Shell: "echo working"}, {SystemdUser: &types.SystemdUserUnit{Unit: "demo.timer"}}, {Shell: "sudo chsh -s zsh"}, {Shell: "touch later"}}
		p := build(ctx, a)
		Expect(p.Spec.Apps[0].App.SelectedOption().Hooks.PostInstall).To(Equal(a.Hooks.PostInstall[:1]))
		Expect(p.Spec.Steps[2].Skip).To(ContainSubstring("demo.timer"))
		Expect(p.Spec.Steps[3].Skip).To(ContainSubstring("login"))
		Expect(p.Spec.Steps[4].Skip).To(ContainSubstring("comes after"))
		for _, hook := range []types.InstallCommand{{Shell: "sudo systemctl enable test"}, {SystemdUser: &types.SystemdUserUnit{Unit: "demo.timer"}}} {
			a.Hooks.PreInstall = []types.InstallCommand{hook}
			Expect(build(ctx, a).Spec.Apps).To(BeEmpty())
		}
	})
	It("leaves out an application whose prerequisite file can't be copied", func(ctx SpecContext) {
		a, b := app("server", "apt"), app("client", "apt")
		b.DependsOn = []string{"server"}
		path := filepath.Join(GinkgoT().TempDir(), "license")
		Expect(os.WriteFile(path, []byte("outside"), 0600)).To(Succeed())
		a.Hooks.PreInstall = []types.InstallCommand{{Copy: &types.CopyCommand{Source: path, Destination: "~/license"}}}
		p := build(ctx, a, b)
		Expect(p.Spec.Apps).To(BeEmpty())
		Expect(p.Spec.Steps[0].Skip).To(And(HavePrefix("pre-install step: "), ContainSubstring("--allow-file")))
		Expect(p.Spec.Steps).To(ContainElement(HaveField("Skip", ContainSubstring("requires server"))))
	})
	It("omits transitive dependents and their inputs when a prerequisite is only partly tried", func(ctx SpecContext) {
		a, b, c := app("client", "apt"), app("server", "apt"), app("ui", "apt")
		a.DependsOn = []string{"server"}
		c.DependsOn = []string{"client"}
		path := filepath.Join(selection.Settings.GetTeamConfigDir(), "private")
		Expect(os.WriteFile(path, []byte("file for client only"), 0600)).To(Succeed())
		a.Hooks.PostInstall = []types.InstallCommand{{Copy: &types.CopyCommand{Source: path, Destination: "~/.client"}}}
		b.Hooks.PostInstall = []types.InstallCommand{{Shell: "systemctl enable server"}}
		p := build(ctx, a, b, c)
		Expect(p.Spec.Apps).To(HaveLen(1))
		Expect(p.Spec.Apps[0].App.Name).To(Equal("server"))
		Expect(p.Spec.Steps[0].Skip).To(ContainSubstring("requires server"))
		Expect(p.Spec.Steps).To(ContainElement(HaveField("Skip", ContainSubstring("requires client"))))
		Expect(p.Labels).NotTo(ContainElement(ContainSubstring(path)))
	})
	It("recognizes whole words in shell text without case folding", func() {
		for _, cmd := range []string{"systemctl", "service", "loginctl", "rc-service", "chsh", "usermod", "gpasswd", "gsettings", "dconf", "kwriteconfig6", "xdg-settings", "modprobe", "reboot", "xdg-open"} {
			Expect(unsupported("true &&\nsudo /usr/bin/"+cmd+" x")).NotTo(BeEmpty(), cmd)
		}
		Expect(unsupported("mysystemctl SERVICE chshell")).To(BeEmpty())
	})
	DescribeTable("reads the commands of a script and not its text", func(script, reason string) {
		if reason == "" {
			Expect(unsupported(script)).To(BeEmpty())
			return
		}
		Expect(unsupported(script)).To(ContainSubstring(reason))
	},
		Entry("comment", "# starts the service with systemctl\ntrue", ""),
		Entry("message", `echo "The download service is not available. Restart docker"`, ""),
		Entry("message argument", `fail "the service is unreachable"`, ""),
		Entry("question about a Mac", `if [ "$(sysctl -n sysctl.proc_translated 2>/dev/null)" = 1 ]; then true; fi`, ""),
		Entry("lookup of sysctl", "command -v sysctl || true", ""),
		Entry("kernel setting", "sudo sysctl -w vm.max_map_count=1", "kernel"),
		Entry("kernel settings file", "sysctl --system", "kernel"),
		Entry("variable before the command", "$SUDO systemctl enable --now example", "systemd"),
		Entry("command in a function", "main() { if true; then service example start; fi; }\nmain", "systemd"),
		Entry("lookup of the command", "command -v systemctl && true", "systemd"),
		Entry("address", "curl -fsSL https://example.com/docker -o x", ""),
		Entry("file name", "test -f /opt/foo.service && rm docker.tar", ""),
		Entry("engine socket", "test -S /var/run/docker.sock", "Docker socket"),
		Entry("nested shell", `sudo sh -c "cd / && chsh -s /bin/zsh"`, "login"),
		Entry("service before the group", "usermod -aG docker me\nsystemctl start docker", "systemd"),
		Entry("text that isn't valid shell", "if then systemctl start x", "systemd"),
	)
	It("omits secrets from plugin settings, provider items and URLs, including options for other systems", func(ctx SpecContext) {
		a := app("a", "apt")
		selection.Settings.Plugins = map[string]map[string]any{"package-manager-apt": {"account": "my-value"}, "package-manager-dnf": {"custom": "unknown"}}
		p := build(ctx, a, app("b", "dnf"))
		Expect(p.Spec.Apps).To(BeEmpty())
		Expect(p.Spec.Plugins).To(BeEmpty())
		Expect(p.Redact("my-value unknown")).NotTo(Or(ContainSubstring("my-value"), ContainSubstring("unknown")))
		selection.Settings.Plugins = nil
		a.Install[0].Config["custom"] = "my-value"
		Expect(build(ctx, a).Spec.Apps).To(BeEmpty())
		a.Install[0].Config = map[string]any{"url": "https://person:pw@registry.example.org"}
		Expect(build(ctx, a).Spec.Apps).To(BeEmpty())
		a.Install[0].Platforms = []string{"windows"}
		a.Install = append(a.Install, app("a", "apt").Install...)
		p = build(ctx, a)
		Expect(p.Spec.Apps).To(HaveLen(1))
		for _, f := range p.Files {
			Expect(string(f.Data)).NotTo(ContainSubstring("person:pw"))
		}
	})
	It("tries an unchanged catalog entry without the schema of its plugin", func(ctx SpecContext) {
		apps, err := config.BundledApplications()
		Expect(err).NotTo(HaveOccurred())
		i := slices.IndexFunc(apps, func(a types.CrossPlatformApp) bool { return a.Name == "GitHub CLI" })
		Expect(i).To(BeNumerically(">=", 0))
		a := apps[i]
		try := func(a types.CrossPlatformApp) []Application {
			p, err := Build(ctx, trybox.Image{}, agentapi.SelectionResult{Settings: selection.Settings, Apps: []types.CrossPlatformApp{a}}, local, pluginschema.NewReadOnlyStore(selection.Settings.HomeDir, noSchemas{}), nil)
			Expect(err).NotTo(HaveOccurred())
			return p.Spec.Apps
		}
		Expect(try(a)).To(HaveLen(1))
		opt := a.SelectedOption().Clone()
		opt.Config["custom"] = "my-value"
		a.Install = []types.InstallOption{opt}
		Expect(try(a)).To(BeEmpty())
	})
	It("copies the signing key of an apt source and hides its folder", func(ctx SpecContext) {
		root := selection.Settings.GetUserConfigDir()
		Expect(os.MkdirAll(filepath.Join(root, "keys"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(root, "keys", "vendor.asc"), []byte("public"), 0600)).To(Succeed())
		source := func(name string) map[string]any {
			section := types.ProviderConfig([]string{"vendor"}, nil)
			section["sources"] = []any{map[string]any{"url": "https://example.com", "key_file": name}}
			types.SetAptKeyFileRoot(section, root)
			return section
		}
		a := app("vendor", "apt")
		a.Install[0].Config = source("keys/vendor.asc")
		settings := source("keys/vendor.asc")
		delete(settings, "packages")
		selection.Settings.Plugins = map[string]map[string]any{"package-manager-apt": settings}
		p := build(ctx, a)
		for _, section := range []map[string]any{p.Spec.Apps[0].App.Install[0].Config, p.Spec.Plugins["package-manager-apt"]} {
			Expect(section["sources"]).To(ConsistOf(And(HaveKeyWithValue("key_file", "0"), HaveKeyWithValue("key_file_root", trybox.Dir+"/files"))))
		}
		Expect(settings["sources"]).To(ConsistOf(HaveKeyWithValue("key_file", "keys/vendor.asc")), "the caller's settings stay")
		Expect(p.Files).To(ContainElement(And(HaveField("Path", trybox.Dir+"/files/0"), HaveField("Data", []byte("public")))))
		for _, f := range p.Files {
			Expect(string(f.Data)).NotTo(ContainSubstring(root))
		}
		a.Install[0].Config = source("keys/missing.asc")
		p = build(ctx, a)
		Expect(p.Spec.Apps).To(BeEmpty())
		Expect(p.Spec.Steps[0].Skip).To(ContainSubstring("signing key"))
	})
	It("doesn't try Git settings that hold a password or token", func(ctx SpecContext) {
		for key, value := range map[string]string{"http.extraheader": "Authorization: basic abc", "sendemail.smtppass": "x", "credential.helper": "!echo password=x"} {
			local = setup.LocalSetup{Shell: "bash", Name: "DevEx Example", Git: []types.GitConfig{{Settings: types.GitSettings{key: value}}}}
			p := build(ctx)
			Expect(p.Spec.Setup.Git).To(BeEmpty(), key)
			Expect(p.Spec.Steps).To(ContainElement(And(HaveField("Group", "Git"), HaveField("Skip", settingsUnavailable))), key)
		}
	})
	It("doesn't try Git aliases that hold a password or token", func(ctx SpecContext) {
		for alias, skipped := range map[string]bool{
			`!curl -H "Authorization: Bearer abcdef" https://example.com`: true,
			"!GITLAB_TOKEN=abcdef glab mr list":                           true,
			"!hub --header ghp_0123456789abcdefABCDEF":                    true,
			`!curl -H "Authorization: Bearer $TOKEN" https://example.com`: false,
			"!GITLAB_TOKEN=$(pass show gitlab) glab mr list":              false,
			"log --format=%h --author=token":                              false,
		} {
			local = setup.LocalSetup{Shell: "bash", Git: []types.GitConfig{{Aliases: map[string]string{"x": alias}}}}
			Expect(build(ctx).Spec.Setup.Git == nil).To(Equal(skipped), alias)
		}
	})
	It("checks Git settings and aliases in the fresh home after setup", func(ctx SpecContext) {
		home := selection.Settings.HomeDir
		l := setup.LocalSetup{Git: []types.GitConfig{{Settings: types.GitSettings{"core.editor": "vim"}, Aliases: map[string]string{"st": "status"}}}}
		Expect(gitProof(ctx, home, l)).To(BeEmpty())
		write := func(value string) {
			Expect(os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n editor = vim\n[alias]\n st = "+value+"\n"), 0600)).To(Succeed())
		}
		write("status")
		Expect(gitProof(ctx, home, l)).To(Equal("2 settings applied"))
		write("log")
		Expect(gitProof(ctx, home, l)).To(BeEmpty())
		write("status\n st = log")
		Expect(gitProof(ctx, home, l)).To(BeEmpty())
	})
	It("reports configured desktop and sign-in work even without applications", func(ctx SpecContext) {
		local = setup.LocalSetup{Shell: "zsh", Host: "github"}
		selection.Settings.DesktopEnvironments.GNOME = config.DesktopEnvConfig{Settings: []types.GnomeSetting{{Name: "desktop"}}, Themes: []types.Theme{{Name: "dark"}}, Extensions: []types.GnomeExtension{{ID: "test@host"}}}
		p := build(ctx)
		Expect(p.Spec.Steps).To(ContainElements(HaveField("Skip", ContainSubstring("sign-in")), HaveField("Skip", ContainSubstring("desktop settings")), HaveField("Skip", ContainSubstring("dark")), HaveField("Skip", ContainSubstring("test@host"))))
	})
	It("does not substitute another option on a stand-in", func(ctx SpecContext) {
		a := app("a", "apt")
		a.Install = append(a.Install, types.InstallOption{Provider: "dnf", Platforms: []string{"fedora"}})
		p := build(ctx, a)
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "fedora", Version: "44"}))
		ready, why := p.Spec.Ready()
		Expect(ready).To(BeEmpty())
		Expect(why["a"]).To(Equal("this computer would use apt, the container dnf"))
	})
	It("copies only required plugin executables and their install records", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("Linux executable permissions")
		}
		path := sdk.PathsForHome(selection.Settings.HomeDir).Plugins()
		Expect(os.MkdirAll(path, 0700)).To(Succeed())
		for _, name := range []string{"devex-plugin-package-manager-apt", ".devex-plugin-package-manager-apt.install.json", "devex-plugin-unused"} {
			Expect(os.WriteFile(filepath.Join(path, name), []byte("{}"), 0700)).To(Succeed())
		}
		p := build(ctx, app("a", "apt"))
		Expect(p.Labels).To(ContainElements(ContainSubstring(".install.json"), ContainSubstring("/plugins/devex-plugin-package-manager-apt")))
		Expect(p.Labels).NotTo(ContainElement(ContainSubstring("unused")))
	})
})

var _ = Describe("container inputs", func() {
	It("allows one file, rejects folders, traversal, credentials, and symlinks to keys", func() {
		settings := config.CrossPlatformSettings{HomeDir: os.Getenv("HOME")}
		root := settings.GetUserConfigDir()
		Expect(os.MkdirAll(root, 0700)).To(Succeed())
		other := GinkgoT().TempDir()
		path := filepath.Join(other, "plain")
		Expect(os.WriteFile(path, []byte("safe"), 0600)).To(Succeed())
		in, err := newInputs(settings, nil)
		Expect(err).NotTo(HaveOccurred())
		_, why := in.copy(path)
		Expect(why).To(ContainSubstring("outside"))
		in, err = newInputs(settings, []string{path})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, []byte("changed"), 0600)).To(Succeed())
		_, why = in.copy(path)
		Expect(why).To(BeEmpty())
		Expect(string(in.files[0].Data)).To(Equal("safe"))
		for _, bad := range []string{other, other + "/../" + filepath.Base(other) + "/plain"} {
			_, err = newInputs(settings, []string{bad})
			Expect(err).To(HaveOccurred())
		}
		for _, name := range []string{".ssh/x", ".gnupg/x", ".aws/x", ".docker/config.json", ".npmrc", ".netrc", ".kube/config", ".config/gh/hosts.yml", "a.pem", "a.key", "ordinary"} {
			file := filepath.Join(root, name)
			Expect(os.MkdirAll(filepath.Dir(file), 0700)).To(Succeed())
			data := "unsafe"
			if name == "ordinary" {
				data = "-----BEGIN OPENSSH PRIVATE KEY-----"
			}
			Expect(os.WriteFile(file, []byte(data), 0600)).To(Succeed())
			_, why = in.copy(file)
			Expect(why).NotTo(BeEmpty(), name)
			_, err = newInputs(settings, []string{file})
			Expect(err).To(HaveOccurred(), name)
		}
		if runtime.GOOS != "windows" {
			link := filepath.Join(root, "link")
			Expect(os.Symlink(filepath.Join(root, "a.key"), link)).To(Succeed())
			_, err = newInputs(settings, []string{link})
			Expect(err).To(HaveOccurred())
		}
	})
	It("doesn't follow a folder that became a link to another place", func() {
		if runtime.GOOS == "windows" {
			Skip("links need extra rights on Windows")
		}
		root, other := GinkgoT().TempDir(), GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(other, "file"), []byte("private"), 0600)).To(Succeed())
		Expect(os.Symlink(other, filepath.Join(root, "folder"))).To(Succeed())
		_, err := readInside(root, filepath.Join("folder", "file"))
		Expect(err).To(HaveOccurred())
	})
	It("passes only remote proxies without credentials", func() {
		for _, v := range []string{"http://localhost:3128", "127.0.0.1:8080", "http://[::1]", "http://u:p@corp", "https://u@corp", "http://127.1:80", "http://0.0.0.0:80", "http://server/?token=x"} {
			Expect(safeProxy(v)).To(BeFalse(), v)
		}
		GinkgoT().Setenv("HTTP_PROXY", "http://corp:3128")
		GinkgoT().Setenv("https_proxy", "https://u:p@corp")
		GinkgoT().Setenv("DEVEX_INPUT_PASSWORD", "no")
		// Windows treats NO_PROXY and no_proxy as the same variable.
		const exclusions = "registry.corp,10.0.0.0/8"
		GinkgoT().Setenv("NO_PROXY", exclusions)
		GinkgoT().Setenv("no_proxy", exclusions)
		env, err := environment("https://example.org")
		Expect(err).NotTo(HaveOccurred())
		Expect(env).To(HaveKeyWithValue("HTTP_PROXY", "http://corp:3128"))
		Expect(env).To(HaveKeyWithValue("NO_PROXY", exclusions))
		Expect(env).To(HaveKeyWithValue("no_proxy", exclusions))
		Expect(env).NotTo(HaveKey("https_proxy"))
		Expect(env).NotTo(HaveKey("DEVEX_INPUT_PASSWORD"))

		GinkgoT().Setenv("NO_PROXY", "u:p@corp")
		GinkgoT().Setenv("no_proxy", "u:p@corp")
		env, err = environment("https://example.org")
		Expect(err).NotTo(HaveOccurred())
		Expect(env).NotTo(Or(HaveKey("NO_PROXY"), HaveKey("no_proxy")))
	})
})
