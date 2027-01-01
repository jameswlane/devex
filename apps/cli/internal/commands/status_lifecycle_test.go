package commands_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// fakeBrewPlugin keeps one marker file per installed item ID, logs every
// request, and fails is-installed for the item named in $HOME/broken. When
// $HOME/query-broken exists, repository-status fails after its first finding.
const fakeBrewPlugin = `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-brew","version":"1.0.0","api_version":2,"provides":["brew"],"schemas":["item","settings"],"commands":[{"name":"install"},{"name":"uninstall"},{"name":"is-installed"},{"name":"repository-status"}]}'
 exit 0
fi
state="$HOME/fake-brew"
mkdir -p "$state"
cat "$2" >> "$state/requests.log"; echo >> "$state/requests.log"
command=$(sed -n 's/.*"command":"\([^"]*\)".*/\1/p' "$2")
id=$(sed -n 's/.*"id":"\([^"]*\)".*/\1/p' "$2")
key=$(echo "$id" | tr ' ' '_')
data=
case "$command" in
 install) : > "$state/$key.installed"; status=installed ;;
 uninstall) rm -f "$state/$key.installed"; status=removed ;;
 is-installed)
  if [ "$(cat "$HOME/broken" 2>/dev/null)" = "$id" ]; then echo 'database is locked' >&2; exit 1; fi
  if [ -e "$state/$key.installed" ]; then status=installed; else status=not_installed; fi ;;
 schema) id=schema; status=planned; data=",\"data\":$(cat "$HOME/schema.json")" ;;
 repository-status)
  status=planned; data=',"data":["fake finding"]'
  if [ -e "$HOME/query-broken" ]; then status=failed; data="$data"',"error":"brew info: exit status 1: no network"'; fi ;;
 *) echo "unexpected command $command" >&2; exit 1 ;;
esac
echo '{"type":"result","item":"'"$id"'","status":"'"$status"'"'"$data"'}' > "$4"
[ "$status" != failed ]
`

// deniedDocker is a docker client that may not use the engine's socket.
const deniedDocker = `case "$1" in
 --version) echo "Docker version 29.1.3, build 1" ;;
 context) echo unix:///var/run/docker.sock ;;
 *) echo 'permission denied while trying to connect to the docker API' >&2; exit 1 ;;
esac`

// writeCommand writes a shell script that a spec runs in place of a command.
func writeCommand(path, body string, mode os.FileMode) {
	GinkgoHelper()
	Expect(os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o600)).To(Succeed())
	Expect(os.Chmod(path, mode)).To(Succeed())
}

type fakeBrewItem struct {
	sdk.PackagesItem
	Cask            bool   `json:"cask,omitempty"`
	InstalledBinary string `json:"installed_binary,omitempty"`
}

var _ = Describe("Install, status and uninstall through one plugin", func() {
	var (
		repo     types.Repository
		settings config.CrossPlatformSettings
		boot     *bootstrap.PluginBootstrap
		home     string
	)

	app := func(name, pkg string, dependsOn ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:        name,
			Description: "fixture",
			Category:    "Development",
			Install: []types.InstallOption{{
				Provider:  "brew",
				DependsOn: dependsOn,
				Config:    map[string]any{"packages": []any{pkg}, "cask": true},
			}},
		}
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX plugin fixture")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		var err error
		home, err = os.UserHomeDir() // the suite points it at a temp dir
		Expect(err).NotTo(HaveOccurred())
		dir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-package-manager-brew"), []byte(fakeBrewPlugin), 0o700)).To(Succeed()) //nolint:gosec // the fake plugin must be executable
		schema, err := json.Marshal(sdk.SchemaDocument("package-manager-brew", "1.0.0", reflect.TypeFor[fakeBrewItem](), reflect.TypeFor[sdk.SettingsBase]()))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(home, "schema.json"), schema, 0o600)).To(Succeed())

		boot, err = bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(installers.SetPluginBootstrapForTesting(boot))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(nil))

		db := datastore.NewInMemorySQLite()
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
		repo = repository.NewRepository(db)
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{app("My Tool", "mytool")}}
	})

	install := func(name string) {
		GinkgoHelper()
		cmd := commands.NewInstallCmdWithPluginProvider(repo, settings, func() *bootstrap.PluginBootstrap { return boot })
		cmd.SetArgs([]string{name, "--non-interactive"})
		captureStatusStdout(func() { Expect(cmd.Execute()).To(Succeed()) })
	}
	uninstall := func(name string) {
		GinkgoHelper()
		cmd := commands.NewUninstallCmd(repo, settings)
		cmd.SetArgs([]string{"--app", name, "--force"})
		captureStatusStdout(func() { Expect(cmd.Execute()).To(Succeed()) })
	}
	// checkStatus decodes all of stdout, so anything but the document fails.
	checkStatus := func(format, name string, args ...string) ([]status.AppStatus, string, error) {
		GinkgoHelper()
		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append([]string{"--app", name, "--format", format}, args...))
		var err error
		stdout := captureStatusStdout(func() { err = cmd.Execute() }) + out.String()
		var results []status.AppStatus
		if format == "json" {
			Expect(json.Unmarshal([]byte(stdout), &results)).To(Succeed(), stdout)
		} else {
			Expect(yaml.Unmarshal([]byte(stdout), &results)).To(Succeed(), stdout)
		}
		return results, errOut.String(), err
	}
	expectInstalled := func(name string, want bool) {
		GinkgoHelper()
		for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
			results, _, err := checkStatus(args[0], name, args[1:]...)
			Expect(results).To(HaveLen(1), "%s %v", name, args)
			Expect(results[0].Name).To(Equal("My Tool"))
			Expect(results[0].Installed).To(Equal(want), "%s %v", name, args)
			if want {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(results[0].Status).To(Equal("not_installed"))
				Expect(err).To(HaveOccurred())
			}
		}
	}

	DescribeTable("keeps the install scope (#1619)", func(scope string, remove bool) {
		settings.ApplicationOverrides[0].Install[0].Scope = scope
		install("My Tool")
		logDir := filepath.Join(home, "fake-brew")
		Expect(os.Remove(filepath.Join(logDir, "requests.log"))).To(Succeed())
		if remove {
			// Only the saved definition can supply the scope now.
			settings.ApplicationOverrides = nil
			uninstall("My Tool")
		} else {
			_, _, err := checkStatus("json", "My Tool")
			Expect(err).NotTo(HaveOccurred())
		}
		data, err := fs.ReadFile(os.DirFS(logDir), "requests.log")
		Expect(err).NotTo(HaveOccurred())
		var checks, removals []string
		dec := json.NewDecoder(bytes.NewReader(data))
		for dec.More() {
			var req sdk.Request
			Expect(dec.Decode(&req)).To(Succeed())
			switch req.Command {
			case sdk.CommandIsInstalled:
				checks = append(checks, req.Options.Scope)
			case sdk.CommandUninstall:
				removals = append(removals, req.Options.Scope)
			}
		}
		if remove {
			Expect(removals).To(Equal([]string{scope}))
		}
		Expect(checks).To(Equal([]string{scope}))
	},
		Entry("status", "user", false),
		Entry("uninstall probe and removal", "user", true),
		Entry("status without a scope", "", false),
		Entry("uninstall without a scope", "", true),
	)

	DescribeTable("accepts the same name and agrees on the state", func(name string) {
		expectInstalled(name, false)
		install(name)
		expectInstalled(name, true)
		uninstall(name)
		Expect(filepath.Join(home, "fake-brew", "My_Tool.installed")).NotTo(BeAnExistingFile())
		expectInstalled(name, false)
	},
		Entry("catalog spelling", "My Tool"),
		Entry("lower case", "my tool"),
		Entry("upper case", "MY TOOL"),
		Entry("kebab-case", "my-tool"),
	)

	DescribeTable("still agrees once the app is gone from the configuration (#903)", func(name string) {
		install(name)
		settings.ApplicationOverrides = nil
		expectInstalled(name, true)
		uninstall(name)
		for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
			results, _, err := checkStatus(args[0], name, args[1:]...)
			Expect(results).To(BeEmpty())
			Expect(err).To(MatchError(ContainSubstring("not known to DevEx")))
		}
	},
		Entry("catalog spelling", "My Tool"),
		Entry("lower case", "my tool"),
		Entry("kebab-case", "my-tool"),
	)

	DescribeTable("meets a dependency on Docker with any engine that works (#1518)", func(docker, sudo string, want status.DependencyStatus, issues []string) {
		// My Tool is installed. Docker's own packages are not, as with docker.io.
		settings.ApplicationOverrides = []types.CrossPlatformApp{app("My Tool", "mytool", "docker"), app("Docker", "docker-ce")}
		Expect(os.Mkdir(filepath.Join(home, "fake-brew"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, "fake-brew", "My_Tool.installed"), nil, 0o600)).To(Succeed())
		bin := GinkgoT().TempDir()
		for name, body := range map[string]string{"docker": docker, "sudo": sudo} {
			writeCommand(filepath.Join(bin, name), body, 0o700)
		}
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		results, _, err := checkStatus("json", "My Tool")
		Expect(results).To(HaveLen(1))
		want.Name = "docker"
		Expect(results[0].Dependencies).To(Equal([]status.DependencyStatus{want}))
		found := slices.DeleteFunc(results[0].Issues, func(issue string) bool { return !strings.Contains(issue, "dependency") })
		if issues == nil {
			Expect(found).To(BeEmpty())
			Expect(err).NotTo(HaveOccurred())
		} else {
			Expect(found).To(Equal(issues))
			Expect(results[0].Status).To(Equal("error"))
			Expect(err).To(HaveOccurred())
		}
	},
		Entry("one this session may use", `case "$1" in version) echo 29.1.3 ;; --version) echo "Docker version 29.1.3, build 1" ;; esac`, "exit 9",
			status.DependencyStatus{Installed: true, Status: "installed", Version: "29.1.3"}, nil),
		Entry("one this session may only use through sudo", deniedDocker, `[ "$1 $2 $3 $4 $5" = "-n docker --host unix:///var/run/docker.sock version" ] && echo 29.1.3`,
			status.DependencyStatus{Installed: true, Status: "installed", Version: "29.1.3"}, nil),
		Entry("but not with a stopped one", "echo 'Cannot connect to the Docker daemon' >&2; exit 1", "exit 9",
			status.DependencyStatus{Status: "not_installed"}, []string{"Missing dependency: docker"}),
		Entry("and says so when it may not ask", deniedDocker, "echo 'sudo: a password is required' >&2; exit 1",
			status.DependencyStatus{Status: "error", Error: "sudo: a password is required"}, []string{"Failed to check dependency docker: sudo: a password is required"}),
	)

	It("ignores a blank name, as install does", func() {
		install("My Tool,")
		expectInstalled("My Tool,", true)
		cmd := commands.NewUninstallCmd(repo, settings)
		cmd.SetArgs([]string{"--apps", "My Tool, ", "--force"})
		captureStatusStdout(func() { Expect(cmd.Execute()).To(Succeed()) })
		expectInstalled(",My Tool", false)
	})

	It("does not mistake a blank name for an app without packages", func() {
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
			Name: "No Packages", Description: "fixture", Category: "Development",
			Install: []types.InstallOption{{Provider: "brew", Config: map[string]any{}}},
		})
		for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
			results, _, err := checkStatus(args[0], ",", args[1:]...)
			Expect(results).To(BeEmpty())
			Expect(err).To(MatchError(ContainSubstring("not known to DevEx")))
		}
		cmd := commands.NewUninstallCmd(repo, settings)
		cmd.SetArgs([]string{"--apps", ",", "--force"})
		captureStatusStdout(func() { Expect(cmd.Execute()).To(MatchError(ContainSubstring("application name is empty"))) })
	})

	It("finds an app the plugin misses in the directory its installer recorded (#753)", func() {
		tool := app("My Tool", "mytool")
		tool.Install[0].Config["installed_binary"] = "mytool"
		tool.Install[0].Config["options"] = map[string]any{"install_dir_file": "~/.mytool/dir"}
		settings.ApplicationOverrides = []types.CrossPlatformApp{tool}
		custom := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(custom, "mytool"), []byte("#!/bin/sh\n"), 0o700)).To(Succeed()) //nolint:gosec // the fake tool must be executable
		Expect(os.MkdirAll(filepath.Join(home, ".mytool"), 0o700)).To(Succeed())
		expectInstalled("My Tool", false)
		Expect(os.WriteFile(filepath.Join(home, ".mytool", "dir"), []byte(custom+"\n"), 0o600)).To(Succeed())
		expectInstalled("My Tool", true)
	})

	It("prefers an app's own name over another app's package name", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{app("Wrapper", "Tool.GUI"), app("Tool.GUI", "realtool")}
		install("tool-gui")
		for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
			results, _, err := checkStatus(args[0], "tool-gui", args[1:]...)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(ConsistOf(HaveField("Name", "Tool.GUI")))
		}
		// Without DevEx's records only the catalog names the app.
		Expect(repo.DeleteApp("Tool.GUI")).To(Succeed())
		Expect(repo.Set("installed-app-definition:tool.gui", "")).To(Succeed())
		for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
			results, _, err := checkStatus(args[0], "tool-gui", args[1:]...)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(ConsistOf(HaveField("Name", "Tool.GUI")))
		}
		uninstall("tool-gui")
		Expect(filepath.Join(home, "fake-brew", "Tool.GUI.installed")).NotTo(BeAnExistingFile())
	})

	It("keeps names apart that differ in more than letter case", func() {
		// U+017F folds to s, but its saved definition has its own key.
		settings.ApplicationOverrides = []types.CrossPlatformApp{app("Sync", "sync"), app("\u017fync", "longsync")}
		install("Sync")
		install("\u017fync")
		Expect(repo.DeleteApp("\u017fync")).To(Succeed())
		name, err := agentapi.CanonicalAppName(repo, settings, "\u017fync")
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("\u017fync"))
	})

	It("checks an app that only has its saved definition left, as uninstall does", func() {
		install("My Tool")
		settings.ApplicationOverrides = nil
		Expect(repo.DeleteApp("My Tool")).To(Succeed())
		results, _, err := checkStatus("json", "my tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(ConsistOf(HaveField("Installed", BeTrue())))
		uninstall("my tool")
		Expect(filepath.Join(home, "fake-brew", "My_Tool.installed")).NotTo(BeAnExistingFile())
	})

	It("shows a query that failed, with its reason, next to the other findings (#1666)", func() {
		install("My Tool")
		Expect(os.WriteFile(filepath.Join(home, "query-broken"), nil, 0o600)).To(Succeed())
		results, _, err := checkStatus("json", "My Tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(results[0].Installed).To(BeTrue())
		Expect(results[0].Status).To(Equal("warning"))
		Expect(results[0].Issues).To(ContainElements("fake finding", And(
			HavePrefix("repository-status failed: "), HaveSuffix("brew info: exit status 1: no network"), Not(ContainSubstring("\n")),
		)))
	})

	It("asks about the package kind that was installed (#893)", func() {
		install("My Tool")
		results, _, err := checkStatus("json", "My Tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(results[0].Issues).To(ContainElement("fake finding"))
		log, err := os.ReadFile(filepath.Join(home, "fake-brew", "requests.log"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(log)).To(MatchRegexp(`"command":"repository-status".*"cask":true`))
	})

	It("keeps --fix progress off stdout (#1069)", func() {
		install("My Tool")
		_, progress, err := checkStatus("yaml", "My Tool", "--fix")
		Expect(err).NotTo(HaveOccurred())
		Expect(progress).To(ContainSubstring("Attempting to fix issues for My Tool"))
	})

	It("does not try to fix an app whose check failed", func() {
		install("My Tool")
		Expect(os.WriteFile(filepath.Join(home, "broken"), []byte("My Tool"), 0o600)).To(Succeed())
		results, progress, err := checkStatus("yaml", "My Tool", "--fix")
		Expect(err).To(HaveOccurred())
		Expect(results[0].Status).To(Equal("error"))
		Expect(progress).NotTo(ContainSubstring("Attempting to fix"))
	})

	Context("with a dependency", func() {
		BeforeEach(func() {
			settings.ApplicationOverrides = []types.CrossPlatformApp{app("Base Lib", "baselib"), app("My Tool", "mytool", "Base Lib")}
			install("My Tool")
		})

		It("reports a failed dependency check as an error, not as missing (#748)", func() {
			Expect(os.WriteFile(filepath.Join(home, "broken"), []byte("Base Lib"), 0o600)).To(Succeed())
			for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
				results, _, err := checkStatus(args[0], "My Tool", args[1:]...)
				Expect(err).To(HaveOccurred())
				Expect(results[0].Status).To(Equal("error"))
				Expect(results[0].Dependencies).To(HaveLen(1))
				Expect(results[0].Dependencies[0].Status).To(Equal("error"))
				Expect(results[0].Dependencies[0].Error).NotTo(BeEmpty())
				Expect(results[0].Issues).To(ContainElement(HavePrefix("Failed to check dependency Base Lib: ")))
				Expect(results[0].Issues).NotTo(ContainElement(ContainSubstring("Missing dependency")))
			}
		})

		It("asks for the dependency's native package, not its display name", func() {
			Expect(os.Remove(filepath.Join(home, "fake-brew", "requests.log"))).To(Succeed())
			results, _, err := checkStatus("json", "My Tool")
			Expect(err).NotTo(HaveOccurred())
			Expect(results[0].Dependencies[0].Status).To(Equal("installed"))
			log, err := os.ReadFile(filepath.Join(home, "fake-brew", "requests.log"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(log)).To(MatchRegexp(`"command":"is-installed".*"packages":\["baselib"\]`))
		})

		It("still reports an absent dependency as missing", func() {
			Expect(os.Remove(filepath.Join(home, "fake-brew", "Base_Lib.installed"))).To(Succeed())
			results, _, err := checkStatus("json", "My Tool")
			Expect(err).To(HaveOccurred())
			Expect(results[0].Status).To(Equal("error"))
			Expect(results[0].Dependencies[0].Status).To(Equal("not_installed"))
			Expect(results[0].Issues).To(ContainElement("Missing dependency: Base Lib"))
		})
	})

	It("checks a dependency through the channel it was installed with (#1461)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		aptPlugin := strings.ReplaceAll(fakeBrewPlugin, "brew", "apt")
		dir := sdk.PathsForHome(home).Plugins()
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-package-manager-apt"), []byte(aptPlugin), 0o700)).To(Succeed()) //nolint:gosec // the fake plugin must be executable
		lib := app("Base Lib", "baselib")
		lib.Install = append([]types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []any{"devex-no-such-lib"}}}}, lib.Install...)
		settings.ApplicationOverrides = []types.CrossPlatformApp{lib, app("My Tool", "mytool", "Base Lib")}

		cmd := commands.NewInstallCmdWithPluginProvider(repo, settings, func() *bootstrap.PluginBootstrap { return boot })
		cmd.SetArgs([]string{"Base Lib", "--channel", "brew", "--non-interactive"})
		captureStatusStdout(func() { Expect(cmd.Execute()).To(Succeed()) })
		install("My Tool")

		for _, args := range [][]string{{"json"}, {"yaml", "--fix"}} {
			own, _, err := checkStatus(args[0], "Base Lib", args[1:]...)
			Expect(err).NotTo(HaveOccurred())
			Expect(own[0].InstallMethod).To(Equal("brew"))
			results, _, err := checkStatus(args[0], "My Tool", args[1:]...)
			Expect(err).NotTo(HaveOccurred())
			Expect(results[0].Dependencies).To(ConsistOf(And(HaveField("Name", "Base Lib"), HaveField("Status", "installed"))))
			Expect(results[0].Issues).NotTo(ContainElement(ContainSubstring("dependency")))
		}

		// Its own status and the dependency check also agree once it is gone.
		Expect(os.Remove(filepath.Join(home, "fake-brew", "Base_Lib.installed"))).To(Succeed())
		results, _, err := checkStatus("json", "My Tool")
		Expect(err).To(HaveOccurred())
		Expect(results[0].Issues).To(ContainElement("Missing dependency: Base Lib"))
	})

	It("reports tracking records it cannot read instead of an unknown app", func() {
		cmd := commands.NewStatusCmdWithPluginProvider(unreadableRepository{repo}, settings, nil)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetArgs([]string{"--app", "My Tool", "--fix"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("database is locked")))
	})
})

type unreadableRepository struct{ types.Repository }

func (unreadableRepository) ListApps() ([]types.AppConfig, error) {
	return nil, errors.New("database is locked")
}

var _ = Describe("Status version of a server", func() {
	DescribeTable("comes from a command outside PATH", func(name, output, version string) {
		if runtime.GOOS == "windows" {
			Skip("uses POSIX shell scripts")
		}
		sbin := GinkgoT().TempDir()
		writeCommand(filepath.Join(sbin, name), `[ "$1" = -v ] && echo "`+output+`"`, 0o700)
		previous := status.SbinDir
		status.SbinDir = sbin
		DeferCleanup(func() { status.SbinDir = previous })
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())

		server := &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}}
		Expect(commands.GetAppVersionForTesting(GinkgoT().Context(), server)).To(Equal(version))
	},
		Entry("nginx", "nginx", "nginx version: nginx/1.24.0 (Ubuntu)", "1.24.0"),
		Entry("Apache on Debian", "apache2", "Server version: Apache/2.4.58 (Ubuntu)", "2.4.58"),
		Entry("Apache on Fedora", "httpd", "Server version: Apache/2.4.62 (Fedora Linux)", "Apache/2.4.62"),
	)
})
