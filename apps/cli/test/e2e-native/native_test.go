//go:build e2e

// Package e2enative_test applies one configuration to a real macOS or Windows
// account and checks the machine itself. test/e2e does the same in Linux
// containers.
package e2enative_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	originalStartup  = "# the user's own line\nexport NATIVE_ORIGINAL=1\n"
	originalExisting = "native_existing=user-original\n"
	startupEntry     = "export DEVEX_NATIVE=ready"
	pathEntry        = "~/.local/share/native-e2e/bin"
)

var (
	host machine
	// timestamp matches the changing part of a backup's name.
	timestamp = regexp.MustCompile(`\d{8}T\d+\.\d+Z?(-\d+)?`)
)

func TestNativeE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "DevEx native macOS and Windows E2E suite")
}

var _ = BeforeSuite(func() {
	// Check this before anything else: the suite installs packages and changes
	// the real profile of the account that runs it.
	Expect(os.Getenv("DEVEX_E2E_NATIVE_SANDBOX")).To(Equal("1"), "refusing to change this account; only .github/workflows/native-e2e.yml sets DEVEX_E2E_NATIVE_SANDBOX=1")
	Expect(runtime.GOOS).To(BeElementOf("darwin", "windows"), "Linux is covered by test/e2e")

	var err error
	host.home, err = os.UserHomeDir()
	Expect(err).NotTo(HaveOccurred())
	host.dirs = devexpaths.ForHome(host.home)
	for _, dir := range []string{host.dirs.Config, host.dirs.Data, host.dirs.State, host.dirs.Cache} {
		Expect(dir).NotTo(BeAnExistingFile(), "the account must not have used DevEx before")
	}
	host.binary = os.Getenv("DEVEX_E2E_BINARY")
	Expect(host.binary).To(BeAnExistingFile(), "DEVEX_E2E_BINARY must name the CLI under test")
	server := sourceRegistry(os.Getenv("DEVEX_E2E_PLUGINS"))
	DeferCleanup(server.Close)
	host.registry = server.URL

	// Relative config_files sources resolve from the CLI's working directory.
	host.work = GinkgoT().TempDir()
	Expect(os.CopyFS(host.work, os.DirFS("testdata"))).To(Succeed())
})

var _ = Describe("Configuration on the real machine", func() {
	for _, command := range []string{"install", "setup"} {
		// ContinueOnFailure: the uninstall step must run, so that setup starts clean.
		Describe(command, Ordered, ContinueOnFailure, func() {
			var (
				startup, configDir, config string
				toolsBefore                []string
				filesBefore                map[string]record
				plan                       string
			)
			apply := func(extra ...string) string {
				GinkgoHelper()
				return host.devex(append([]string{command, "--non-interactive", "--config", config}, extra...)...)
			}

			BeforeAll(func() {
				config = filepath.Join(host.work, "native", "config.yaml")
				configDir = filepath.Join(host.home, ".config", "native-e2e")
				startup = filepath.Join(host.home, startupFile())
				// The first pass leaves its startup file backup and hook output behind.
				leftovers, err := filepath.Glob(startup + ".devex-bak-*")
				Expect(err).NotTo(HaveOccurred())
				for _, path := range append(leftovers, configDir, filepath.Join(host.home, "native-e2e")) {
					Expect(os.RemoveAll(path)).To(Succeed())
				}

				Expect(os.WriteFile(startup, []byte(originalStartup), 0644)).To(Succeed())
				Expect(os.MkdirAll(configDir, 0755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(configDir, "existing.conf"), []byte(originalExisting), 0640)).To(Succeed())
				toolsBefore = host.installedTools()
				Expect(strings.Join(toolsBefore, "\n")).NotTo(Or(ContainSubstring("pastel"), ContainSubstring("hexyl")), "the runner must not have the tools yet")
				filesBefore = host.userFiles()
			})

			It("previews the run without changing anything", func() {
				plan = apply("--dry-run")
				Expect(host.installedTools()).To(Equal(toolsBefore))
				Expect(changes(filesBefore, host.userFiles())).To(BeEmpty())
			})

			It("previews exactly what the next steps find on the machine", func() {
				method, existing := "brew", filepath.Join(configDir, "existing.conf")
				hook := []string{
					"Pre-install hook:",
					`| command -v hexyl >/dev/null && mkdir -p "$HOME/native-e2e" &&`,
					`|   echo "hexyl=present" > "$HOME/native-e2e/pre-install"`,
				}
				if runtime.GOOS == "windows" {
					method, hook = "winget", nil
				}
				name := host.machineName()
				want := append([]string{
					"Applications by configuration tier:",
					"applications list in the CLI config file: native-hexyl, native-pastel",
					fmt.Sprintf("Machine name: %s, no folder %s", name, filepath.Join(host.dirs.Config, "config", "machines", name)),
					"Would install native-hexyl via channel " + method,
				}, hook...)
				want = append(want,
					fmt.Sprintf("Copy %s -> %s (create parent directories)", filepath.Join("native", "app.conf"), filepath.Join(configDir, "new", "app.conf")),
					fmt.Sprintf("Back up %s -> %s.<time>.devex-bak", existing, existing),
					fmt.Sprintf("Copy %s -> %s (create parent directories)", filepath.Join("native", "existing.conf"), existing),
					fmt.Sprintf("Post-install shell_init: add %s to %s", startupEntry, startup),
					fmt.Sprintf("Post-install PATH: add %s to %s", pathEntry, startup),
					`| case ":$PATH:" in *":$HOME/.local/share/native-e2e/bin:"*) ;; *) export PATH="$HOME/.local/share/native-e2e/bin:$PATH" ;; esac`,
					"Would install native-pastel via channel "+method,
				)
				// Leave out the scope details and setup's list of Windows prerequisites.
				details := regexp.MustCompile(` \(channels: .*$`)
				ignored := regexp.MustCompile(`^(Hooks and configuration copies: |Windows prerequisites:$|\S (Developer Mode|Win32 long paths|PowerShell 7|Windows Terminal): )`)
				var got []string
				for _, line := range strings.Split(timestamp.ReplaceAllString(plan, "<time>"), "\n") {
					if line = strings.TrimSpace(line); line != "" && !ignored.MatchString(line) {
						got = append(got, details.ReplaceAllString(line, ""))
					}
				}
				Expect(got).To(Equal(want))
			})

			It("installs both tools, dependency first", func() {
				awake := host.watchCaffeinate()
				output := apply()
				Expect(awake()).To(Equal(runtime.GOOS == "darwin"), "a Mac must stay awake during the install")
				first, second := strings.Index(output, "installed native-hexyl\n"), strings.Index(output, "installed native-pastel\n")
				Expect(first).To(BeNumerically(">=", 0), output)
				Expect(second).To(BeNumerically(">", first), output)
				Expect(output).To(ContainSubstring("installed 2 of 2 applications"))
				for _, tool := range []string{"hexyl", "pastel"} {
					_, err := host.run(host.commandPath(tool), "--version")
					Expect(err).NotTo(HaveOccurred(), "%s must run", tool)
				}
			})

			It("writes the files, the backups and nothing else", func() {
				got := changes(filesBefore, host.userFiles())
				want := []string{
					startupFile(),
					startupFile() + ".devex-bak-<time>",
					".config/native-e2e/existing.conf",
					".config/native-e2e/existing.conf.<time>.devex-bak",
					".config/native-e2e/new",
					".config/native-e2e/new/app.conf",
				}
				if runtime.GOOS != "windows" {
					want = append(want, "native-e2e", "native-e2e/pre-install")
					Expect(filepath.Join(host.home, "native-e2e", "pre-install")).To(haveContent("hexyl=present\n"))
				}
				Expect(got).To(ConsistOf(want))
				Expect(filepath.Join(configDir, "new", "app.conf")).To(haveContent("native_app=managed\n"))
				Expect(filepath.Join(configDir, "existing.conf")).To(haveContent("native_existing=managed\n"))
				backups, err := filepath.Glob(filepath.Join(configDir, "existing.conf.*.devex-bak"))
				Expect(err).NotTo(HaveOccurred())
				Expect(backups).To(HaveEach(haveContent(originalExisting)))
			})

			It("sets the startup line and PATH in a new shell", func() {
				content, err := os.ReadFile(startup)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(content)).To(HavePrefix(originalStartup))
				output, err := host.run(filepath.Base(loginShell()), "-ic", `printf '%s\n' "$NATIVE_ORIGINAL" "$DEVEX_NATIVE" "${PATH%%:*}" "$HOME"`)
				Expect(err).NotTo(HaveOccurred())
				lines := strings.Split(strings.TrimSpace(output), "\n")
				Expect(lines).To(HaveLen(4))
				Expect(lines[:3]).To(Equal([]string{"1", "ready", strings.Replace(pathEntry, "~", lines[3], 1)}))
			})

			It("reports both apps as installed and healthy", func() {
				output := host.devex("status", "--all", "--format", "json", "--config", config)
				var apps []struct {
					Name      string   `json:"name"`
					Installed bool     `json:"installed"`
					Status    string   `json:"status"`
					Issues    []string `json:"issues"`
				}
				Expect(json.Unmarshal([]byte(output), &apps)).To(Succeed(), output)
				summary := make([]string, 0, len(apps))
				for _, app := range apps {
					summary = append(summary, fmt.Sprintf("%s installed=%t %s %v", app.Name, app.Installed, app.Status, app.Issues))
				}
				Expect(summary).To(ConsistOf("native-hexyl installed=true healthy []", "native-pastel installed=true healthy []"))
			})

			It("changes nothing on a second run", func() {
				tools, files := host.installedTools(), host.repeatable()
				time.Sleep(1100 * time.Millisecond) // so that a rewritten file gets a new time
				awake := host.watchCaffeinate()
				output := apply()
				Expect(awake()).To(BeFalse(), "nothing is installed")
				Expect(output).To(ContainSubstring("skipped native-hexyl (already installed)"))
				Expect(output).To(ContainSubstring("skipped native-pastel (already installed)"))
				Expect(output).To(ContainSubstring("installed 0 of 2 applications"))
				Expect(host.installedTools()).To(Equal(tools))
				Expect(changes(files, host.repeatable())).To(BeEmpty())
			})

			It("gives the original files back on uninstall", func() {
				host.devex("uninstall", "--apps", "native-pastel,native-hexyl", "--force", "--config", config)
				Expect(host.installedTools()).To(Equal(toolsBefore))
				// DevEx keeps the startup file's backup and the folder it made, and
				// doesn't undo what the hook wrote.
				want := []string{".config/native-e2e/new", startupFile() + ".devex-bak-<time>"}
				if runtime.GOOS != "windows" {
					want = append(want, "native-e2e", "native-e2e/pre-install")
				}
				got := changes(withoutTimes(filesBefore), withoutTimes(host.userFiles()))
				Expect(got).To(ConsistOf(want))
			})
		})
	}
})

// macOS runs its hook as part of the configuration above.
var _ = Describe("Windows hooks", func() {
	It("loads PowerShell profiles in both console hosts and preserves the user's lines on uninstall", func(ctx SpecContext) {
		if runtime.GOOS != "windows" {
			Skip("only for Windows")
		}
		account := host
		account.powerShell = true
		editions, err := powershell.Editions(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(editions).To(HaveLen(2))
		const original = "\xef\xbb\xbf$env:NATIVE_ORIGINAL = 'kept'\r\n"
		for _, e := range editions {
			Expect(e.Blocked).To(BeEmpty(), e.Name)
			Expect(os.MkdirAll(filepath.Dir(e.Profile), 0700)).To(Succeed())
			Expect(os.WriteFile(e.Profile, []byte(original), 0600)).To(Succeed())
		}
		const app = "native-powershell"
		config := filepath.Join(host.work, "native", "hooks.yaml")
		install := []string{"install", app, "--non-interactive", "--config", config}
		preview := account.devex(append(slices.Clone(install), "--dry-run")...)
		for _, e := range editions {
			Expect(preview).To(ContainSubstring(e.Profile))
			Expect(os.ReadFile(e.Profile)).To(BeEquivalentTo(original))
		}
		uninstalled := false
		DeferCleanup(func() {
			if !uninstalled {
				account.devex("uninstall", "--app", app, "--force", "--config", config)
			}
		})
		account.devex(install...)
		first := map[string][]byte{}
		for _, e := range editions {
			first[e.Profile], err = os.ReadFile(e.Profile)
			Expect(err).NotTo(HaveOccurred())
			output, err := account.run(e.Program, "-NonInteractive", "-Command", `$env:NATIVE_ORIGINAL; $env:DEVEX_NATIVE; native-test extra; ($env:PATH -split ';')[0]`)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(output)).To(Equal("kept\nready\ncalled\nextra\n"+filepath.Join(host.home, ".local", "share", "native-e2e", "bin")), e.Name)
		}
		Expect(account.devex(install...)).To(ContainSubstring("skipped " + app))
		for _, e := range editions {
			Expect(os.ReadFile(e.Profile)).To(Equal(first[e.Profile]))
		}
		account.devex("uninstall", "--app", app, "--force", "--config", config)
		uninstalled = true
		for _, e := range editions {
			Expect(os.ReadFile(e.Profile)).To(BeEquivalentTo(original))
		}
	})
	DescribeTable("checks shell hooks before installation", func(scope string) {
		if runtime.GOOS != "windows" {
			Skip("only for Windows")
		}
		app, config := "native-"+scope+"-hook", filepath.Join(host.work, "native", "hooks.yaml")
		install := []string{"install", app, "--non-interactive", "--config", config}
		preview := host.devex(append(slices.Clone(install), "--dry-run")...)
		marker := filepath.Join(host.home, "native-e2e", scope+"-hook")
		if scope == "user" {
			Expect(preview).To(ContainSubstring(app + " would fail:"))
			Expect(preview).NotTo(ContainSubstring("Would install " + app))
			out, err := host.run(host.binary, install...)
			Expect(err).To(MatchError(ContainSubstring("exit status 1")))
			Expect(out).To(ContainSubstring("failed " + app + ":"))
			Expect(host.commandPath("hexyl")).NotTo(BeAnExistingFile())
			Expect(marker).NotTo(BeAnExistingFile())
			return
		}
		Expect(preview).To(ContainSubstring("Post-install hook (scope=system"))
		DeferCleanup(func() {
			host.devex("uninstall", "--app", app, "--force", "--config", config)
			Expect(host.commandPath("hexyl")).NotTo(BeAnExistingFile())
		})
		host.devex(install...)
		Expect(host.commandPath("hexyl")).To(BeAnExistingFile())
		Expect(marker).To(haveContent("ran\n"))
	},
		Entry("refuses a machine package with a user hook", "user"),
		Entry("runs a system hook elevated", "system"),
	)
})
