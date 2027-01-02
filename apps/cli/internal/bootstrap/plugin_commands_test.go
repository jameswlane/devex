package bootstrap_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Registered plugin commands", func() {
	var home, dir string
	var registry *httptest.Server
	var payload []byte
	var checksum string
	var registryVersion string
	var requests []string
	var stdout, stderr bytes.Buffer
	var execute, executeRoot func(context.Context, ...string) error

	script := func(name, version string) []byte {
		info, err := json.Marshal(sdk.PluginInfo{APIVersion: sdk.APIVersion, Name: name, Version: version, Description: "recorder", Commands: []sdk.PluginCommand{{Name: "record"}, {Name: "fail"}, {Name: "wait"}, {Name: "env"}, {Name: sdk.CommandIsInstalled}}})
		Expect(err).NotTo(HaveOccurred())
		return []byte("#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n printf '%s\\n' '" + string(info) + "'\n exit 0\nfi\nREQ=\"$2\"\nCMD=$(sed -n 's/.*\"command\":\"\\([^\"]*\\)\".*/\\1/p' \"$REQ\")\ncase \"$CMD\" in\n fail) echo failure >&2; exit 23;;\n wait) exec sleep 30;;\n env) echo \"DEVEX_DRY_RUN=$DEVEX_DRY_RUN\"; exit 0;;\n schema) printf '{\"type\":\"result\",\"item\":\"schema\",\"status\":\"installed\",\"data\":{\"ok\":true}}\\n' >> \"$4\"; exit 0;;\n describe) if grep -q '\"target_command\":\"switch\"' \"$REQ\"; then echo 'Error: cannot describe \"switch\"' >&2; exit 3; fi;;\n is-installed) for id in $(grep -o '\"id\":\"[^\"]*\"' \"$REQ\" | cut -d'\"' -f4); do printf '{\"type\":\"result\",\"item\":\"%s\",\"status\":\"not_installed\"}\\n' \"$id\" >> \"$4\"; done; exit 0;;\nesac\ncat \"$REQ\"\nprintf '\\n'\ncat\necho diagnostic >&2\nfor id in $(grep -o '\"id\":\"[^\"]*\"' \"$REQ\" | cut -d'\"' -f4); do printf '{\"type\":\"result\",\"item\":\"%s\",\"status\":\"installed\"}\\n' \"$id\" >> \"$4\"; done\n")
	}
	install := func(name, version string) string {
		path := filepath.Join(dir, "devex-plugin-"+name)
		Expect(os.WriteFile(path, script(name, version), 0o755)).To(Succeed())
		return path
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("shell recorder requires a POSIX host")
		}
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_UNATTENDED", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("TERM", "xterm")
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		// Keep the fake home authoritative even when the suite is launched under sudo.
		original := sdk.NewPrivilegeResolver
		resolver := original()
		resolver.Elevated = false
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		viper.Reset()
		DeferCleanup(viper.Reset)
		dir = sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		payload = script("recorder", "2.0.0")
		checksum = fmt.Sprintf("%x", sha256.Sum256(payload))
		requests = nil
		registryVersion = "2.0.0"
		registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, r.URL.Path)
			metadata := sdk.PluginMetadata{PluginInfo: sdk.PluginInfo{Name: "recorder", Version: registryVersion, Description: "recorder plugin"}, Binaries: map[string]sdk.PlatformBinary{runtime.GOOS + "-" + runtime.GOARCH: {URL: registry.URL + "/binary", Checksum: checksum, Size: int64(len(payload))}}}
			switch r.URL.Path {
			case "/api/v1/registry":
				_ = json.NewEncoder(w).Encode(sdk.PluginRegistry{Plugins: map[string]sdk.PluginMetadata{"recorder": metadata}})
			case "/api/v1/plugins/recorder":
				_ = json.NewEncoder(w).Encode(metadata)
			case "/binary", "/api/v1/plugins/recorder/download/" + runtime.GOOS + "-" + runtime.GOARCH:
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
		stdout.Reset()
		stderr.Reset()
		executeRoot = func(ctx context.Context, args ...string) error {
			stdout.Reset()
			stderr.Reset()
			root := commands.NewRootCmd("test", nil, config.CrossPlatformSettings{})
			root.SetIn(strings.NewReader("input\n"))
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs(args)
			return root.ExecuteContext(ctx)
		}
		execute = func(ctx context.Context, args ...string) error {
			return executeRoot(ctx, append([]string{"plugin"}, args...)...)
		}
	})

	It("registers useful help without contacting the registry", func() {
		Expect(execute(context.Background(), "--help")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("run"))
		Expect(stdout.String()).To(ContainSubstring("update"))
		Expect(requests).To(BeEmpty())
	})
	It("lists installed versions, paths, latest versions, and update status as JSON and a table", func() {
		path := install("recorder", "1.0.0")
		Expect(execute(context.Background(), "list", "--format", "json")).To(Succeed())
		var rows []map[string]any
		Expect(json.Unmarshal(stdout.Bytes(), &rows)).To(Succeed())
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]).To(HaveKeyWithValue("version", "1.0.0"))
		Expect(rows[0]).To(HaveKeyWithValue("latest_version", "2.0.0"))
		Expect(rows[0]).To(HaveKeyWithValue("path", path))
		Expect(rows[0]).To(HaveKeyWithValue("update_available", true))
		Expect(execute(context.Background(), "list")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("update available"))
	})
	It("handles an absent plugin directory and invalid list format", func() {
		Expect(os.Remove(dir)).To(Succeed())
		Expect(execute(context.Background(), "list", "--format", "json")).To(Succeed())
		Expect(strings.TrimSpace(stdout.String())).To(Equal("[]"))
		Expect(execute(context.Background(), "list", "--format", "yaml")).To(MatchError(ContainSubstring("use table or json")))
	})
	It("shows local metadata and forwards structured request, stdin, stdout, and stderr without registry access", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "info", "recorder")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("Version: 1.0.0"))
		Expect(execute(context.Background(), "run", "recorder", "record", "--literal=two words", "--", "-x")).To(Succeed())
		lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		Expect(lines).To(HaveLen(2))
		var req sdk.Request
		Expect(json.Unmarshal([]byte(lines[0]), &req)).To(Succeed())
		Expect(req.APIVersion).To(Equal(sdk.APIVersion))
		Expect(req.Command).To(Equal("record"))
		Expect(string(req.Settings)).To(ContainSubstring(`"literal":"two words"`))
		Expect(req.Items).To(HaveLen(1))
		Expect(string(req.Items[0])).To(ContainSubstring(`"id":"-x"`))
		Expect(lines[1]).To(Equal("input"))
		Expect(stderr.String()).To(ContainSubstring("diagnostic"))
		Expect(requests).To(BeEmpty())
	})
	sourcePolicy := func(rules string) {
		teamDir := filepath.Join(home, "team")
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte("version: '1'\nname: acme\nsources:\n  "+rules+"\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		previous := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "missing-system-policy.yaml")
		security.ResetOrgPolicyCache()
		DeferCleanup(func() {
			security.SystemOrgPolicyPath = previous
			security.ResetOrgPolicyCache()
		})
	}
	It("checks plugin run settings against organization source policy before running", func() {
		install("recorder", "1.0.0")
		sourcePolicy("deny: ['https://evil.example/']")
		// The recorder publishes no usable schema, so settings it would
		// receive cannot be checked and the run is refused before it starts.
		Expect(execute(context.Background(), "run", "recorder", "record", "--url=https://evil.example/x")).To(MatchError(
			ContainSubstring("recorder settings section")))
		Expect(stdout.String()).NotTo(ContainSubstring(`"command":"record"`))
		Expect(execute(context.Background(), "run", "recorder", "record", "git")).To(MatchError(
			ContainSubstring("recorder item section")))
		Expect(stdout.String()).NotTo(ContainSubstring(`"command":"record"`))
		// A run with no settings and no operands has nothing to check.
		Expect(execute(context.Background(), "run", "recorder", "record")).To(Succeed())
	})

	It("checks a plugin run operand by what the command does with it (#1256)", func() {
		schema := `{"properties":{"item":{"type":"object","x-devex-operand-sources":{"record":"image"},"properties":{"id":{"type":"string"},"packages":{"type":"array","items":{"type":"string"}}}},"settings":{"type":"object","properties":{}}}}`
		plugin := strings.Replace(string(script("recorder", "1.0.0")), `{"ok":true}`, schema, 1)
		Expect(plugin).To(ContainSubstring("x-devex-operand-sources"))
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-recorder"), []byte(plugin), 0o755)).To(Succeed())
		sourcePolicy("allow: ['docker.io/']")

		Expect(execute(context.Background(), "run", "recorder", "record", "evil.example/img:1")).To(MatchError(And(
			ContainSubstring("sources.allow"), ContainSubstring("evil.example/img:1"))))
		Expect(execute(context.Background(), "run", "recorder", "describe", "record", "evil.example/img:1")).To(MatchError(ContainSubstring("sources.allow")))
		Expect(stdout.String()).NotTo(ContainSubstring(`"command":"record"`))
		Expect(execute(context.Background(), "run", "recorder", "record", "postgres:16")).To(Succeed())
		Expect(execute(context.Background(), "run", "recorder", sdk.CommandIsInstalled, "postgres16")).To(MatchError(
			ContainSubstring("not installed: postgres16")), "the plugin ran: this command takes no image")
	})

	It("runs a lookup of a denied source, as a template step does", func() {
		schema := `{"properties":{"item":{"type":"object","properties":{"id":{"type":"string","x-devex-source":"url"}}},"settings":{"type":"object","properties":{}}}}`
		plugin := strings.Replace(string(script("recorder", "1.0.0")), `{"ok":true}`, schema, 1)
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-recorder"), []byte(plugin), 0o755)).To(Succeed())
		sourcePolicy("deny: ['https://denied.example/']")

		Expect(execute(context.Background(), "run", "recorder", "record", "https://denied.example/x.sh")).To(MatchError(ContainSubstring("sources.deny")))
		Expect(execute(context.Background(), "run", "recorder", sdk.CommandIsInstalled, "https://denied.example/x.sh")).To(MatchError(
			ContainSubstring("not installed")), "the plugin ran")
	})

	It("reports a plugin built for an older protocol before checking the command", func() {
		info, err := json.Marshal(sdk.PluginInfo{APIVersion: 1, Name: "recorder", Version: "1.0.0", Commands: []sdk.PluginCommand{{Name: "legacy"}}})
		Expect(err).NotTo(HaveOccurred())
		old := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n printf '%s\\n' '" + string(info) + "'\n exit 0\nfi\nexit 99\n"
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-recorder"), []byte(old), 0o755)).To(Succeed())
		// plugin run never contacts the registry, so it names the update command
		// instead of calling the current command unknown.
		Expect(execute(context.Background(), "run", "recorder", "record", "git")).To(MatchError(ContainSubstring("devex plugin update recorder")))
		Expect(requests).To(BeEmpty())
	})
	It("runs only installed current plugins for previews, without downloading or updating", func(ctx SpecContext) {
		b, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		requests = nil
		_, err = b.RunInstalledPlugin(ctx, "recorder", sdk.NewRequest("record"), sdk.PluginRunOptions{})
		Expect(err).To(MatchError(ContainSubstring("not installed")))
		info, err := json.Marshal(sdk.PluginInfo{APIVersion: 1, Name: "recorder", Version: "1.0.0", Commands: []sdk.PluginCommand{{Name: "record"}}})
		Expect(err).NotTo(HaveOccurred())
		old := []byte("#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n printf '%s\\n' '" + string(info) + "'\n exit 0\nfi\nexit 99\n")
		path := filepath.Join(dir, "devex-plugin-recorder")
		Expect(os.WriteFile(path, old, 0o755)).To(Succeed())
		Expect(b.GetManager().DiscoverPluginsWithContext(ctx)).To(Succeed())
		_, err = b.RunInstalledPlugin(ctx, "recorder", sdk.NewRequest("record"), sdk.PluginRunOptions{})
		Expect(err).To(MatchError(ContainSubstring("devex plugin update recorder")))
		Expect(requests).To(BeEmpty())
		Expect(os.ReadFile(path)).To(Equal(old))
	})
	It("exits nonzero when is-installed reports a missing item", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "run", "recorder", sdk.CommandIsInstalled, "curl")).To(MatchError(ContainSubstring("not installed: curl")))
	})

	It("prints the item-from-operand result as JSON", func(ctx SpecContext) {
		path := filepath.Join(dir, "devex-plugin-converter")
		fixture := `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"converter","version":"1.0.0","api_version":2,"commands":[{"name":"item-from-operand"}]}'
 exit 0
fi
echo '{"type":"result","item":"widget","status":"planned","data":{"packages":["converted"]}}' > "$4"
`
		Expect(os.WriteFile(path, []byte(fixture), 0o700)).To(Succeed())
		Expect(execute(ctx, "run", "converter", sdk.CommandItemFromOperand, "widget")).To(Succeed())
		Expect(stdout.String()).To(MatchJSON(`{"packages":["converted"]}`))
	})

	It("shows command help for --help and never runs the command", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "run", "recorder", "record", "git", "--help")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("devex plugin run recorder record"))
		Expect(stdout.String()).NotTo(ContainSubstring(`"command":"record"`))
		Expect(stderr.String()).NotTo(ContainSubstring("diagnostic"))
	})

	It("runs schema and describe, which every provider answers without declaring them", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "run", "recorder", "schema")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring(`{"ok":true}`))
		Expect(execute(context.Background(), "run", "recorder", "describe", "record", "git")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring(`"target_command":"record"`))
		Expect(stdout.String()).To(ContainSubstring(`"id":"git"`))
	})
	It("tells the user to update the plugin when describe returns exit code 3", func() {
		install("tool-shell", "0.4.1")
		err := execute(context.Background(), "run", "tool-shell", "describe", "switch", "--shell=zsh")
		Expect(err).To(MatchError(And(
			ContainSubstring("tool-shell (0.4.1)"),
			ContainSubstring("describe switch"),
			ContainSubstring("devex plugin update tool-shell"),
		)))
	})
	It("preserves child exit status and cancellation", func() {
		install("recorder", "1.0.0")
		err := execute(context.Background(), "run", "recorder", "fail")
		var child *exec.ExitError
		Expect(errors.As(err, &child)).To(BeTrue())
		Expect(child.ExitCode()).To(Equal(23))
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		Expect(execute(ctx, "run", "recorder", "wait")).To(MatchError(context.DeadlineExceeded))
	})
	It("rejects missing plugins, unknown commands, traversal, and incomplete arguments", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "run", "absent", "record")).To(MatchError(ContainSubstring("devex plugin install absent")))
		Expect(execute(context.Background(), "run", "recorder", "unknown")).To(MatchError(ContainSubstring("unknown command")))
		Expect(execute(context.Background(), "install", "../bad")).To(HaveOccurred())
		Expect(execute(context.Background(), "run", "recorder")).To(HaveOccurred())
		Expect(requests).To(BeEmpty())
	})
	It("searches and installs checksum-verified plugins through the registry", func() {
		Expect(execute(context.Background(), "search", "recorder")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("recorder 2.0.0"))
		Expect(execute(context.Background(), "install", "recorder")).To(Succeed())
		Expect(filepath.Join(dir, "devex-plugin-recorder")).To(BeAnExistingFile())
		Expect(filepath.Join(dir, ".devex-plugin-recorder.install.json")).To(BeAnExistingFile())
	})
	It("previews installs under dry-run without downloading or writing files", func() {
		binaryPath := filepath.Join(dir, "devex-plugin-recorder")
		recordPath := filepath.Join(dir, ".devex-plugin-recorder.install.json")
		for _, args := range [][]string{{"--dry-run", "install", "recorder"}, {"install", "recorder", "--dry-run"}} {
			Expect(execute(context.Background(), args...)).To(Succeed())
			Expect(stdout.String()).To(ContainSubstring("Would install recorder 2.0.0"))
			Expect(stdout.String()).To(ContainSubstring("Checksum: " + checksum))
			Expect(stdout.String()).To(ContainSubstring("Path: " + binaryPath))
			Expect(binaryPath).NotTo(BeAnExistingFile())
			Expect(recordPath).NotTo(BeAnExistingFile())
		}
		Expect(requests).NotTo(ContainElement(ContainSubstring("/binary")))
		Expect(requests).NotTo(ContainElement(ContainSubstring("/download/")))
	})
	It("previews removal under dry-run without deleting the binary or install record", func() {
		path := install("recorder", "1.0.0")
		recordPath := filepath.Join(dir, ".devex-plugin-recorder.install.json")
		Expect(os.WriteFile(recordPath, []byte("original record"), 0o600)).To(Succeed())
		Expect(execute(context.Background(), "--dry-run", "remove", "recorder")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("Would remove recorder"))
		Expect(stdout.String()).To(ContainSubstring("Binary: " + path))
		Expect(stdout.String()).To(ContainSubstring("Install record: " + recordPath))
		Expect(stdout.String()).To(ContainSubstring("Commands that would stop working: devex plugin run recorder {record, fail, wait, env, is-installed}"))
		Expect(path).To(BeAnExistingFile())
		Expect(recordPath).To(BeAnExistingFile())
		data, err := os.ReadFile(recordPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("original record"))
	})
	It("previews updates under dry-run without replacing files or downloading binaries", func() {
		path := install("recorder", "1.0.0")
		recordPath := filepath.Join(dir, ".devex-plugin-recorder.install.json")
		Expect(os.WriteFile(recordPath, []byte("original record"), 0o600)).To(Succeed())
		Expect(execute(context.Background(), "--dry-run", "update", "recorder")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("Would update recorder from 1.0.0 to 2.0.0"))
		Expect(stdout.String()).To(ContainSubstring("Checksum: " + checksum))
		Expect(stdout.String()).To(ContainSubstring("Path: " + path))
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(Equal(script("recorder", "1.0.0")))
		data, err = os.ReadFile(recordPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("original record"))
		Expect(requests).NotTo(ContainElement(ContainSubstring("/binary")))
		Expect(requests).NotTo(ContainElement(ContainSubstring("/download/")))
	})
	It("applies global flags before plugin run and forwards the remaining arguments as a v2 request", func() {
		install("recorder", "1.0.0")
		Expect(executeRoot(context.Background(), "--verbose", "plugin", "run", "recorder", "record", "--literal=two words", "--", "-x")).To(Succeed())
		Expect(viper.GetBool("verbose")).To(BeTrue())
		lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		Expect(lines).To(HaveLen(2))
		var req sdk.Request
		Expect(json.Unmarshal([]byte(lines[0]), &req)).To(Succeed())
		Expect(req.Command).To(Equal("record"))
		Expect(string(req.Settings)).To(ContainSubstring(`"literal":"two words"`))
		Expect(lines[1]).To(Equal("input"))
		Expect(requests).To(BeEmpty())
	})
	It("passes the global dry-run setting to the plugin", func() {
		install("recorder", "1.0.0")
		GinkgoT().Setenv("DEVEX_DRY_RUN", "")
		Expect(executeRoot(context.Background(), "plugin", "run", "recorder", "env")).To(Succeed())
		Expect(stdout.String()).To(Equal("DEVEX_DRY_RUN=false\n"))
		Expect(executeRoot(context.Background(), "--dry-run", "plugin", "run", "recorder", "env")).To(Succeed())
		Expect(stdout.String()).To(Equal("DEVEX_DRY_RUN=true\n"))
	})

	It("resolves dry-run precedence for plugin run across global flag, typed flag, env, and config", func() {
		install("recorder", "1.0.0")
		runRequest := func(args ...string) sdk.Request {
			Expect(executeRoot(context.Background(), args...)).To(Succeed())
			firstLine, _, _ := strings.Cut(stdout.String(), "\n")
			var req sdk.Request
			Expect(json.Unmarshal([]byte(firstLine), &req)).To(Succeed())
			return req
		}

		// Env true alone sets request dry_run to true.
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		Expect(runRequest("plugin", "run", "recorder", "record").Options.DryRun).To(BeTrue())

		// Env true + typed --dry-run=false -> request dry_run is false.
		Expect(runRequest("plugin", "run", "recorder", "record", "--dry-run=false").Options.DryRun).To(BeFalse())

		// Env true + --dry-run=false after -- stays an operand; env still wins.
		Expect(runRequest("plugin", "run", "recorder", "record", "--", "--dry-run=false").Options.DryRun).To(BeTrue())

		// Env true + global --dry-run=false -> request dry_run is false.
		Expect(runRequest("--dry-run=false", "plugin", "run", "recorder", "record").Options.DryRun).To(BeFalse())

		// Global --dry-run + typed --dry-run=false -> global flag still previews.
		GinkgoT().Setenv("DEVEX_DRY_RUN", "")
		Expect(runRequest("--dry-run", "plugin", "run", "recorder", "record", "--dry-run=false").Options.DryRun).To(BeTrue())
		Expect(runRequest("plugin", "run", "--dry-run", "recorder", "record", "--dry-run=false").Options.DryRun).To(BeTrue())

		// Config file dry-run: true + typed --dry-run=false -> request dry_run is false.
		cfgPath := filepath.Join(home, "dry-run-config.yaml")
		Expect(os.WriteFile(cfgPath, []byte("dry-run: true\n"), 0o600)).To(Succeed())
		Expect(runRequest("--config", cfgPath, "plugin", "run", "recorder", "record").Options.DryRun).To(BeTrue())
		Expect(runRequest("--config", cfgPath, "plugin", "run", "recorder", "record", "--dry-run=false").Options.DryRun).To(BeFalse())
	})

	It("does not let the plugin inherit a DEVEX_DRY_RUN that a flag overruled", func() {
		install("recorder", "1.0.0")
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		Expect(executeRoot(context.Background(), "plugin", "run", "recorder", "env", "--dry-run=false")).To(Succeed())
		Expect(stdout.String()).To(Equal("DEVEX_DRY_RUN=false\n"))
		Expect(executeRoot(context.Background(), "--dry-run=false", "plugin", "run", "recorder", "env")).To(Succeed())
		Expect(stdout.String()).To(Equal("DEVEX_DRY_RUN=false\n"))
	})

	It("shows run help instead of treating --help as a plugin name", func() {
		Expect(execute(context.Background(), "run", "--help")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("run <name> <command> [args...]"))
		Expect(stderr.String()).NotTo(ContainSubstring("Usage of plugin-run"))
	})
	It("shows run help even when the config file cannot be loaded", func() {
		missing := filepath.Join(home, "missing.yaml")
		Expect(executeRoot(context.Background(), "--config", missing, "plugin", "run", "--help")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("run <name> <command> [args...]"))
		Expect(executeRoot(context.Background(), "--config", missing, "plugin", "run", "recorder", "record")).To(MatchError(ContainSubstring("missing.yaml")))
		Expect(requests).To(BeEmpty())
	})
	It("updates named plugins and --all and removes binaries with their install records", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "update", "recorder")).To(Succeed())
		Expect(execute(context.Background(), "info", "recorder")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("Version: 2.0.0"))
		Expect(execute(context.Background(), "update", "--all")).To(Succeed())
		Expect(execute(context.Background(), "remove", "recorder")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("Commands that will stop working"))
		Expect(filepath.Join(dir, "devex-plugin-recorder")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(dir, ".devex-plugin-recorder.install.json")).NotTo(BeAnExistingFile())
	})
	It("reports already-current plugins as up to date without downloading them again", func() {
		Expect(execute(context.Background(), "install", "recorder")).To(Succeed())
		path := filepath.Join(dir, "devex-plugin-recorder")
		before, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		requests = nil
		for _, args := range [][]string{{"update", "recorder"}, {"--dry-run", "update", "recorder"}, {"update", "--all"}} {
			Expect(execute(context.Background(), args...)).To(Succeed())
			Expect(stdout.String()).To(Equal("recorder is up to date (2.0.0)\n"), "args: %v", args)
		}
		Expect(requests).NotTo(ContainElement(ContainSubstring("/binary")))
		Expect(requests).NotTo(ContainElement(ContainSubstring("/download/")))
		after, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(after.ModTime()).To(Equal(before.ModTime()))
	})
	It("retains the previous binary and record when an update fails checksum verification", func() {
		path := install("recorder", "1.0.0")
		record := filepath.Join(dir, ".devex-plugin-recorder.install.json")
		Expect(os.WriteFile(record, []byte("old record"), 0o600)).To(Succeed())
		checksum = strings.Repeat("0", 64)
		Expect(execute(context.Background(), "update", "--all")).To(MatchError(ContainSubstring("checksum verification failed")))
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(Equal(script("recorder", "1.0.0")))
		data, err = os.ReadFile(record)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("old record"))
	})
	It("keeps the previous executable when a checksum-valid download has invalid metadata", func() {
		path := install("recorder", "1.0.0")
		payload = []byte("#!/bin/sh\necho invalid-json\n")
		checksum = fmt.Sprintf("%x", sha256.Sum256(payload))
		Expect(execute(context.Background(), "update", "recorder")).To(MatchError(ContainSubstring("invalid metadata")))
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(Equal(script("recorder", "1.0.0")))
	})

	It("protects critical plugins unless forced and identifies affected commands", func() {
		path := install("package-manager-apt", "1.0.0")
		Expect(execute(context.Background(), "remove", "package-manager-apt")).To(MatchError(ContainSubstring("without --force")))
		Expect(path).To(BeAnExistingFile())
		Expect(execute(context.Background(), "remove", "package-manager-apt", "--force")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("devex install"))
		Expect(path).NotTo(BeAnExistingFile())
	})
	It("continues update --all after a failure and reports it", func() {
		install("a-missing", "1.0.0")
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "update", "--all")).To(MatchError(ContainSubstring("a-missing")))
		Expect(stdout.String()).To(ContainSubstring("Updated recorder"))
	})
	It("supports offline local listing and rejects network operations", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "list", "--offline", "--format", "json")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring(`"latest_version":"unknown"`))
		Expect(execute(context.Background(), "search", "--offline")).To(MatchError(ContainSubstring("disabled by --offline")))
		Expect(requests).To(BeEmpty())
	})
	It("lists installed plugins when the registry is unavailable", func() {
		install("recorder", "1.0.0")
		registry.Close()
		Expect(execute(context.Background(), "list", "--format", "json")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring(`"latest_version":"unknown"`))
		Expect(stderr.String()).To(ContainSubstring("latest registry versions unavailable"))
	})

	It("cancels a registry request with the command context", func() {
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		DeferCleanup(slow.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", slow.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		Expect(execute(ctx, "search")).To(MatchError(ContainSubstring("context deadline exceeded")))
	})

	It("validates all update targets and the --all selection before downloading", func() {
		install("recorder", "1.0.0")
		Expect(execute(context.Background(), "update")).To(HaveOccurred())
		Expect(execute(context.Background(), "update", "recorder", "--all")).To(HaveOccurred())
		Expect(execute(context.Background(), "update", "recorder", "missing")).To(HaveOccurred())
		Expect(requests).To(BeEmpty())
	})
	Describe("EnsurePluginVersionWithContext", func() {
		var pb *bootstrap.PluginBootstrap
		BeforeEach(func() {
			var err error
			pb, err = bootstrap.NewPluginBootstrap(false)
			Expect(err).NotTo(HaveOccurred())
		})
		It("updates an installed plugin that is older than the required version", func() {
			install("recorder", "1.0.0")
			plugin, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.Version).To(Equal("2.0.0"))
			data, err := os.ReadFile(filepath.Join(dir, "devex-plugin-recorder"))
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(payload))
		})
		It("uses a plugin that already meets the required version without contacting the registry", func() {
			install("recorder", "2.1.0")
			plugin, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(err).NotTo(HaveOccurred())
			Expect(plugin.Version).To(Equal("2.1.0"))
			Expect(requests).To(BeEmpty())
		})
		It("accepts a locally built plugin whose version is not semantic", func() {
			install("recorder", "dev")
			_, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(err).NotTo(HaveOccurred())
			Expect(requests).To(BeEmpty())
		})
		It("keeps the installed plugin and names the fix when the registry has nothing new enough", func() {
			original := script("recorder", "1.0.0")
			install("recorder", "1.0.0")
			_, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "3.0.0")
			Expect(err).To(MatchError(ContainSubstring("plugin recorder 1.0.0 is older than the required 3.0.0")))
			Expect(err).To(MatchError(ContainSubstring("registry's latest release is \"2.0.0\"")))
			data, err := os.ReadFile(filepath.Join(dir, "devex-plugin-recorder"))
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal(original))
			Expect(requests).NotTo(ContainElement(ContainSubstring("/binary")))
			Expect(requests).NotTo(ContainElement(ContainSubstring("/download/")))
		})
		It("does not download a registry release whose version cannot be compared", func() {
			install("recorder", "1.0.0")
			registryVersion = "unknown"
			_, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(err).To(MatchError(ContainSubstring(`registry's latest release is "unknown"`)))
			Expect(requests).NotTo(ContainElement(ContainSubstring("/download/")))
		})
		It("does not download an update under --offline and names the fix", func() {
			install("recorder", "1.0.0")
			viper.Set("offline", true)
			_, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(err).To(MatchError(ContainSubstring("plugin recorder 1.0.0 is older than the required 2.0.0")))
			Expect(err).To(MatchError(ContainSubstring("devex plugin update recorder")))
			Expect(requests).To(BeEmpty())
		})
		It("does not download an update under --skip-plugin-download and names the fix", func() {
			install("recorder", "1.0.0")
			viper.Set("skip-plugin-download", true)
			_, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(err).To(MatchError(ContainSubstring("devex plugin update recorder")))
			Expect(errors.Is(err, bootstrap.ErrPluginOutdated)).To(BeTrue())
			Expect(requests).To(BeEmpty())
		})
		It("reports a missing plugin folder as a missing plugin under --skip-plugin-download", func() {
			Expect(os.RemoveAll(dir)).To(Succeed())
			viper.Set("skip-plugin-download", true)
			_, err := pb.EnsurePluginVersionWithContext(context.Background(), "recorder", "2.0.0")
			Expect(errors.Is(err, bootstrap.ErrPluginNotInstalled)).To(BeTrue())
			Expect(err).NotTo(MatchError(ContainSubstring("plugin directory")))
			Expect(requests).To(BeEmpty())
		})
	})
})
