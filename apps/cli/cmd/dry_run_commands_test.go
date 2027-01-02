package main_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"

	devex "github.com/jameswlane/devex/apps/cli/cmd"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// dryRunCase is one dry run of a command on the prepared home folder.
type dryRunCase struct {
	// args follow the command. {repo}, {backup}, {older}, {init} and {bin} stand
	// for values of the prepared home.
	args string
	// says must be in the output. It shows that the command got to its work, and
	// didn't just fail before it.
	says string
	// fails is set for a command that can't have a dry run, and refuses it.
	fails bool
	// asks are the programs the command may run, because they only read.
	asks []string
}

func says(text string) []dryRunCase { return []dryRunCase{{says: text}} }

func with(args, text string, asks ...string) []dryRunCase {
	return []dryRunCase{{args: args, says: text, asks: asks}}
}

func refuses(args, text string) []dryRunCase {
	return []dryRunCase{{args: args, says: text, fails: true}}
}

const planDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// Programs that only read.
var (
	gitFetch  = []string{"git init", "git remote add", "git fetch", "git -c core.hooksPath=/dev/null", "git -c advice.detachedHead=false", "git rev-parse"}
	hostFacts = []string{"git config --global --get", "docker info", "dpkg-query", "systemctl show", "systemctl is-active", "systemctl --user show"}
)

// dryRunCases has at least one dry run for every command of the CLI. A command
// that writes, deletes or runs something must say here what it would do.
var dryRunCases = map[string][]dryRunCase{
	"":                      says("Next steps:"),
	"add":                   with("tool --custom --yes --description d --linux-package x --linux-method apt", "Configuration preview: add custom application tool"),
	"agent apply":           with("", "tool-agents was asked for a dry run of diff"),
	"agent diff":            says("tool-agents was asked for a dry run of diff"),
	"agent doctor":          with("", "Agent Doctor", "claude --version", "claude auth status", "systemctl is-active"),
	"agent init":            with("--project-dir {repo}", "Would"),
	"agent install-skill":   with("--agent claude --scope user", "Would install: "),
	"agent login":           with("claude", "Would run: {bin}/claude auth login"),
	"agent sandbox":         says("the sandbox report is not recorded"),
	"agent skills add":      {{args: "tstack --agent claude --scope user", says: "tstack", fails: true, asks: gitFetch}},
	"agent skills list":     says("No agent skill packs installed"),
	"agent skills remove":   refuses("tstack --agent claude --scope user", "has no installed skills"),
	"agent skills update":   says("No installed skill packs"),
	"approval keygen":       append(with("--out new.pem", "Would write new.pem"), refuses("--out approver.pem", "never overwrites a key")...),
	"approval sign":         with(planDigest+" --key approver.pem --approver me --out new.json", "Would write new.json"),
	"approval verify":       refuses("approval.json", "approv"),
	"cache cleanup":         says("Dry run mode"),
	"cache clear":           with("", "Would delete 2 file(s):"),
	"cache config":          says("Cache Configuration"),
	"cache list":            says(""),
	"cache metrics":         says("No performance metrics"),
	"cache remove":          with("{artifact}", "Would remove cache entry"),
	"cache stats":           says("Cache Statistics"),
	"completion":            with("bash", "bash completion"),
	"config apply":          says("0 updated, 0 failed"),
	"config backup compare": with("{backup} {backup}", "Comparing"),
	"config backup create":  says("Would back up"),
	"config backup delete":  with("{backup}", "Would delete backup {backup}"),
	"config backup list":    says("{backup}"),
	"config backup pull":    with("remote-copy", "Would download backup remote-copy"),
	"config backup push":    with("{backup}", "Would upload backup {backup}"),
	"config backup remote":  says("remote-copy"),
	"config backup restore": with("{backup}", "Would put back 1 file(s):"),
	"config diff":           with("{backup}", "Comparing"),
	"config edit":           append(with("system", "Would open"), with("dotfiles", "Would open 1 file(s)")...),
	"config effective":      says("applications"),
	"config export":         append(with("--output all.yaml", "Would write all.yaml"), append(with("--format json", "Would write devex-config-"), with("--bundle --compress", "Would write devex-config-")...)...),
	"config import":         with("import.yaml --force", "dry run: true"),
	"config inheritance":    says("Inheritance"),
	"config show":           says("Configuration Summary"),
	"config validate":       says("Validating"),

	"config environment init":   append(with("prod", "Would write 1 file(s):"), with("prod --copy-from staging", "Would write 1 file(s):")...),
	"config environment list":   says("staging"),
	"config environment status": says("Environment"),

	"config team init":   append(with("--force", "Would write"), with("--force --from-user", "Would write")...),
	"config team status": says("Team Configuration Status"),
	"config team sync":   append(with("{repo} --force", "to a backup folder"), with("", "Would pull branch main")...),

	"config undo last":      says("Would undo"),
	"config undo list":      says("{init}"),
	"config undo operation": with("{init}", "Would undo"),
	"config undo status":    says("Undo System Status"),

	"config version compatibility": with("{older}", "Compatibility Report"),
	"config version list":          says("{older}"),
	"config version migrate":       with("9.0.0 --force", "Would migrate from"),
	"config version rollback":      with("{older}", "Would roll back to version {older}"),
	"config version show":          says("Configuration Version"),
	"config version update":        says("Would create version"),

	"detect":                append(says("Python"), with("--output found.json", "Would write found.json")...),
	"detect analyze":        says("Python"),
	"detect apply":          with("--yes", "Would add"),
	"detect suggest":        says("Python"),
	"devcontainer generate": with("--apps git", "Would write .devcontainer/devcontainer.json"),
	"dotfiles rollback":     with("--yes", "No deployed dotfiles"),
	"dotfiles status":       says("No dotfiles have been synced"),
	"dotfiles sync":         with("--yes --repo {repo}", "Dry run: nothing changed.", gitFetch...),
	"init": slices.Concat(
		with("--profile minimal --force", "Would save the profile's stack"),
		with("--import init.yaml --force", "Would replace 1 file(s):"),
		with("--export", "applications:")),
	"install":   append(with("git", "Would install git", hostFacts...), with("--template databases --non-interactive", "databases", hostFacts...)...),
	"inventory": says("docker"),
	"list":      append(says("List applications"), with("installed", "docker", hostFacts...)...),
	"maintain":  with("--template databases --non-interactive", "databases", hostFacts...),
	"mcp serve": says(""),
	"paths":     says("Config: "),
	"platform":  says(runtime.GOARCH),

	"plugin info":     with("tool-kept", "greet"),
	"plugin install":  with("tool-stackdetector", "Would install tool-stackdetector"),
	"plugin list":     says("tool-kept"),
	"plugin registry": says("Plugin Registry Configuration"),
	"plugin remove":   with("tool-kept --force", "Would remove tool-kept"),
	"plugin run":      append(with("tool-kept greet", "tool-kept was asked for a dry run of greet"), refuses("tool-old greet", "a dry run can't update the plugin")...),
	"plugin schema":   with("tool-kept", "properties"),
	"plugin search":   with("stack", "tool-stackdetector"),
	"plugin update":   with("tool-kept", "tool-kept"),

	"policy show":    says("No organization policy"),
	"profile create": append(with("fresh", "Would create profile fresh"), with("fresh --from staging", "Would write 1 file(s):")...),
	"profile list":   says("staging"),
	"profile show":   with("staging", "Profile: staging"),
	"profile switch": with("staging", "Would switch from dev to staging"),

	"recover": append(
		with("--execute reset-config-defaults --error invalid-yaml-parse-config --operation config", "Would execute recovery option"),
		says("")...),
	"remote install":  {{args: "git --host nobody@127.0.0.1", says: "exit status 1", fails: true, asks: []string{"ssh "}}},
	"remove":          with("git --force --cascade", "Would remove application"),
	"rollback":        append(with("--list", "Available Rollbacks"), with("--run run-1", "run-1", hostFacts...)...),
	"runs audit":      says("["),
	"runs list":       says("run-1"),
	"runs operations": with("run-1", "operation-1"),
	"runs resources":  with("run-1", "devex-postgres"),
	"runs resume":     refuses("run-1", "resume does not support --dry-run"),
	"runs show":       with("run-1", "databases"),
	"self-update":     with("--rollback", "Would restore"),
	"setup":           with("--non-interactive", "apps to install", hostFacts...),
	"shell":           with("zsh", "Would change the login shell to {bin}/zsh"),
	"status": append(
		// It reports the broken service as any status does, so it fails.
		[]dryRunCase{{args: "--app docker --fix", says: "Would start service: docker", fails: true, asks: append(hostFacts, "docker ")}},
		with("--template databases --non-interactive", "databases", hostFacts...)...),
	"system": says("System Configuration"),

	"template check-updates":  says("up to date"),
	"template info":           with("backend", "Template Information"),
	"template init":           says("Would register"),
	"template list":           says("backend"),
	"template plan":           with("minimal", "Template Plan"),
	"template status":         says("Template System Status"),
	"template update":         with("--all --force", "Would record template"),
	"template validate":       with("minimal", "is valid"),
	"template custom create":  with("mine", "Would create template 'mine'"),
	"template custom export":  with("demo", "Would write demo-v1.0.0.zip"),
	"template custom info":    with("demo", "Template Information"),
	"template custom install": append(with("./template", "Would install template 'demo'"), with("x --git https://user:secret@example.com/x.git", "Would clone https://")...),
	"template custom list":    says("demo"),
	"template custom remove":  with("demo", "Would remove template 'demo'"),
	"template custom update":  with("demo --version 2.0.0", "Would set its version to 2.0.0"),

	"undo":      append(says("Would undo"), with("{init}", "Would undo")...),
	"uninstall": with("--app docker --force", "Would", hostFacts...),
	"update":    with("", `devex-plugin-package-manager-apt "update"`, hostFacts...),
	"upgrade":   with("", `devex-plugin-package-manager-apt "upgrade"`, hostFacts...),
}

func init() {
	dryRunCases["try run-plan"] = refuses("x y", "only inside a devex try container")
	if runtime.GOOS != "linux" {
		dryRunCases["try"] = refuses("ripgrep", "devex try can't run on")
	} else if _, err := trybox.ImageFor(platform.DetectPlatform()); err != nil {
		dryRunCases["try"] = refuses("ripgrep", err.Error())
	} else {
		// The Docker stub fails its version probe and there is no Podman.
		// No further engine commands should run, even read-only ones.
		dryRunCases["try"] = with("ripgrep", "Files to copy:", "docker --version\n")
	}
	// These only print their help.
	for _, group := range []string{
		"agent", "agent skills", "approval", "cache", "config", "config backup", "config environment", "config team",
		"config undo", "config version", "devcontainer", "dotfiles", "mcp", "plugin", "policy", "profile", "remote",
		"runs", "template", "template custom",
	} {
		dryRunCases[group] = says("Usage:")
	}
}

// dryRunWays are the three ways to ask for a dry run.
var dryRunWays = []string{"flag", "environment", "configuration file"}

var _ = Describe("A dry run of every command (#1695)", func() {
	It("has a case for each command and none for a command that is gone", func() {
		var known []string
		var walk func(cmd *cobra.Command)
		walk = func(cmd *cobra.Command) {
			if cmd.Runnable() || !cmd.HasParent() {
				known = append(known, strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), "devex")))
			}
			for _, child := range cmd.Commands() {
				walk(child)
			}
		}
		walk(commands.NewRootCmd("test", nil, config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}))
		Expect(slices.Collect(maps.Keys(dryRunCases))).To(ConsistOf(known),
			"add a new command to dryRunCases: show that it changes nothing in a dry run, or that it refuses one")
	})

	for _, way := range dryRunWays {
		It("changes nothing when the "+way+" asks for it", func(ctx SpecContext) {
			if runtime.GOOS != "linux" {
				Skip("the prepared home describes a Linux computer")
			}
			type job struct {
				command string
				dryRunCase
			}
			var jobs []job
			for _, command := range slices.Sorted(maps.Keys(dryRunCases)) {
				for _, run := range dryRunCases[command] {
					jobs = append(jobs, job{command, run})
				}
			}
			packages, err := testhelper.PackagesDir()
			Expect(err).NotTo(HaveOccurred())
			firstParty, err := providers.ReadMetadataDir(packages)
			Expect(err).NotTo(HaveOccurred())
			binary, plugins := devex.CLIBinary(), dryRunPlugins(ctx, firstParty)
			workers := min(runtime.NumCPU(), 4)
			problems := make([]string, len(jobs))
			var group sync.WaitGroup
			for worker := range workers {
				root := GinkgoT().TempDir()
				group.Go(func() {
					defer GinkgoRecover()
					home := prepareDryRunHome(ctx, binary, root, way, firstParty, plugins)
					for i := worker; i < len(jobs); i += workers {
						problems[i] = home.check(ctx, jobs[i].command, jobs[i].dryRunCase)
					}
				})
			}
			group.Wait()
			problems = slices.DeleteFunc(problems, func(problem string) bool { return problem == "" })
			if len(problems) > 0 {
				Fail(strings.Join(problems, "\n\n"))
			}
		}, SpecTimeout(5*time.Minute))
	}
})

// dryRunHome is a home folder that has been used, with every program that DevEx
// could run replaced by one that records the call.
type dryRunHome struct {
	binary, way, root, calls string
	env                      []string
	values                   *strings.Replacer
}

// run executes DevEx and returns its output. prepare makes the changes.
func (h *dryRunHome) run(ctx context.Context, prepare bool, args ...string) (string, error) {
	env := h.env
	switch {
	case prepare:
		args = append([]string{"--dry-run=false"}, args...)
	case h.way == "flag":
		args = append(args, "--dry-run")
	case h.way == "environment":
		env = append(slices.Clip(env), "DEVEX_DRY_RUN=true")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.binary, args...)
	cmd.Dir, cmd.Env = filepath.Join(h.root, "work"), env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// check returns what is wrong with a dry run, or "".
func (h *dryRunHome) check(ctx context.Context, command string, run dryRunCase) string {
	_ = os.Remove(h.calls)
	before := h.snapshot()
	output, err := h.run(ctx, false, strings.Fields(command+" "+h.values.Replace(run.args))...)
	var problems []string
	if after := h.snapshot(); !maps.Equal(before, after) {
		for path, content := range after {
			if old, existed := before[path]; !existed {
				problems = append(problems, "created "+path)
			} else if old != content {
				problems = append(problems, "changed "+path)
			}
		}
		for path := range before {
			if _, kept := after[path]; !kept {
				problems = append(problems, "deleted "+path)
			}
		}
	}
	calls, _ := os.ReadFile(h.calls)
	for call := range strings.Lines(string(calls)) {
		if !slices.ContainsFunc(run.asks, func(allowed string) bool { return strings.HasPrefix(call, allowed) }) {
			problems = append(problems, "ran "+strings.TrimSpace(call))
		}
	}
	if (err != nil) != run.fails {
		problems = append(problems, fmt.Sprintf("ended with: %v", err))
	}
	if expected := h.values.Replace(run.says); !strings.Contains(output, expected) {
		problems = append(problems, fmt.Sprintf("didn't say %q", expected))
	}
	if strings.Contains(output, "hunter2") || strings.Contains(output, "user:secret") {
		problems = append(problems, "printed a secret")
	}
	if len(problems) == 0 {
		return ""
	}
	slices.Sort(problems)
	output = strings.Join(slices.DeleteFunc(strings.Split(output, "\n"), func(line string) bool { return strings.HasPrefix(line, "INFO ") }), "\n")
	if len(output) > 2000 {
		output = output[:1000] + "\n...\n" + output[len(output)-1000:]
	}
	return fmt.Sprintf("devex %s %s:\n  %s\n%s", command, run.args, strings.Join(problems, "\n  "), output)
}

// snapshot describes every file, folder and link in the home, working and
// temporary folders. Downloaded catalog, registry and plugin copies are left
// out: a dry run may refresh those in DevEx's cache (see global-flags.mdx).
func (h *dryRunHome) snapshot() map[string]string {
	refreshed := func(path string) bool {
		name, cached := strings.CutPrefix(path, "home/cache")
		return cached && (name == "" || strings.HasPrefix(name, "/applications-") || name == "/plugins" ||
			name == "/plugins/registry.json" || strings.HasPrefix(name, "/plugins/preview"))
	}
	found := map[string]string{}
	root, err := os.OpenRoot(h.root)
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	defer root.Close()
	for _, top := range []string{"home", "work", "tmp", "repo"} {
		err := fs.WalkDir(root.FS(), top, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || refreshed(path) {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			content := info.Mode().String()
			switch {
			case info.Mode().IsRegular():
				data, err := root.ReadFile(path)
				if err != nil {
					return err
				}
				sum := sha256.Sum256(data)
				content += hex.EncodeToString(sum[:])
			case info.Mode()&fs.ModeSymlink != 0:
				target, err := root.Readlink(path)
				if err != nil {
					return err
				}
				content += target
			}
			found[path] = content
			return nil
		})
		if err != nil {
			found["error in "+top] = err.Error()
		}
	}
	return found
}

// dryRunPlugins builds the plugin that the prepared home uses, and returns the
// script of each plugin by name.
func dryRunPlugins(ctx context.Context, firstParty map[string]sdk.PluginMetadata) map[string]string {
	GinkgoHelper()
	binary := testhelper.Executable(GinkgoT().TempDir(), "plugin")
	output, err := exec.CommandContext(ctx, "go", "build", "-o", binary, "../internal/testhelper/testdata/dryrunplugin").CombinedOutput() //nolint:gosec // fixed fixture in this repository
	Expect(err).NotTo(HaveOccurred(), string(output))
	scripts := map[string]string{}
	for name, commands := range map[string][]string{
		"package-manager-apt": {"install", "update", "upgrade", "uninstall", "is-installed"},
		"tool-agents":         {"apply", "diff"},
		"tool-kept":           {"greet"},
		"tool-old":            {"greet"},
		"tool-stackdetector":  {"report"},
	} {
		info := firstParty[name].PluginInfo
		info.Name, info.Version, info.APIVersion, info.SupportsDescribe = name, "1.0.0", sdk.APIVersion, true
		info.Commands = nil
		for _, command := range commands {
			info.Commands = append(info.Commands, sdk.PluginCommand{Name: command, Description: command + " things"})
		}
		data, err := json.Marshal(info)
		Expect(err).NotTo(HaveOccurred())
		scripts[name] = fmt.Sprintf("#!/bin/sh\nexport DRY_RUN_PLUGIN='%s'\nexec '%s' \"$@\"\n", strings.ReplaceAll(string(data), "'", ""), binary)
	}
	return scripts
}

// dryRunServer stands in for the plugin registry and for a backup bucket. It
// accepts no writes.
func dryRunServer(firstParty map[string]sdk.PluginMetadata, plugins map[string]string) *httptest.Server {
	manifest := `{"id":"remote-copy","encrypted":false,"sha256":"` + strings.Repeat("a", 64) + `","size":7}`
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "a dry run must not write", http.StatusForbidden)
			return
		}
		metadata := func(name string) sdk.PluginMetadata {
			script := plugins[name]
			return sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{Name: name, Version: "1.0.0", Description: name, APIVersion: 2},
				Binaries: map[string]sdk.PlatformBinary{runtime.GOOS + "-" + runtime.GOARCH: {
					URL: server.URL + "/" + name, Checksum: fmt.Sprintf("%x", sha256.Sum256([]byte(script))), Size: int64(len(script)),
				}},
			}
		}
		base := path.Base(strings.Split(r.URL.Path, "/download/")[0])
		switch {
		case strings.HasPrefix(r.URL.Path, "/bucket/") && r.URL.Query().Has("list-type"):
			fmt.Fprint(w, `<ListBucketResult><Contents><Key>devex-backups/remote-copy.json</Key><Size>7</Size></Contents></ListBucketResult>`)
		case strings.HasPrefix(r.URL.Path, "/bucket/") && strings.HasPrefix(base, "remote-copy"):
			w.Header().Set("Last-Modified", time.Unix(0, 0).UTC().Format(http.TimeFormat))
			fmt.Fprint(w, manifest)
		case strings.HasPrefix(r.URL.Path, "/bucket/"):
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<Error><Code>NoSuchKey</Code></Error>`)
		case strings.Contains(r.URL.Path, "/download/") && plugins[base] != "":
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(plugins[base]))
		case plugins[base] != "":
			_ = json.NewEncoder(w).Encode(metadata(base))
		case strings.Contains(r.URL.Path, "registry"):
			registry := sdk.PluginRegistry{LastUpdated: time.Now(), Plugins: maps.Clone(firstParty)}
			for name := range plugins {
				registry.Plugins[name] = metadata(name)
			}
			_ = json.NewEncoder(w).Encode(registry)
		default:
			http.NotFound(w, r)
		}
	}))
	return server
}

// prepareDryRunHome uses DevEx for real to fill a home folder, so a dry run has
// something to delete, replace and undo.
func prepareDryRunHome(ctx context.Context, binary, root, way string, firstParty map[string]sdk.PluginMetadata, plugins map[string]string) *dryRunHome {
	GinkgoHelper()
	h := &dryRunHome{binary: binary, way: way, root: root, calls: filepath.Join(root, "calls")}
	home, work, bin := filepath.Join(root, "home"), filepath.Join(root, "work"), filepath.Join(root, "bin")
	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	program := func(name, script string) {
		GinkgoHelper()
		write(filepath.Join(bin, name), "#!/bin/sh\necho \""+name+" $*\" >> '"+h.calls+"'\n"+script)
		Expect(os.Chmod(filepath.Join(bin, name), 0o700)).To(Succeed())
	}
	git, err := exec.LookPath("git")
	Expect(err).NotTo(HaveOccurred())
	program("git", "exec '"+git+"' \"$@\"\n")
	program("systemctl", "printf 'Id=docker.service\\nLoadState=loaded\\nActiveState=inactive\\n'\n")
	for _, name := range []string{"apt", "apt-get", "chsh", "claude", "code", "curl", "dconf", "dnf", "docker", "dpkg", "dpkg-query", "fish", "flatpak", "gsettings", "loginctl", "mise", "npm", "pacman", "pip", "snap", "ssh", "sudo", "unzip", "usermod", "vim", "wget", "zsh", "zypper"} {
		program(name, "exit 1\n")
	}
	for _, name := range []string{"bash", "cat", "diff", "env", "id", "ls", "sh", "tar", "uname"} {
		if path, err := exec.LookPath(name); err == nil {
			Expect(os.Symlink(path, filepath.Join(bin, name))).To(Succeed())
		}
	}
	Expect(os.MkdirAll(filepath.Join(root, "tmp"), 0o750)).To(Succeed())

	server := dryRunServer(firstParty, plugins)
	DeferCleanup(server.Close)
	dirs := map[string]string{}
	for _, name := range []string{"config", "data", "state", "cache"} {
		dirs[name] = filepath.Join(home, name)
	}
	h.env = append(testhelper.ProfileEnv(home),
		"DEVEX_CONFIG_DIR="+dirs["config"], "DEVEX_DATA_DIR="+dirs["data"], "DEVEX_STATE_DIR="+dirs["state"], "DEVEX_CACHE_DIR="+dirs["cache"],
		"PATH="+bin, "TMPDIR="+filepath.Join(root, "tmp"), "USER=tester", "SHELL=/bin/bash", "TERM=dumb", "NO_COLOR=1", "EDITOR=vim",
		"GIT_ALLOW_PROTOCOL=file", // no spec may use the internet
		"DEVEX_DISABLE_UPDATE_CHECK=true", "DEVEX_PLUGIN_REGISTRY_URL="+server.URL,
		"DEVEX_BACKUP_PASSPHRASE=hunter2", "AWS_ACCESS_KEY_ID=key", "AWS_SECRET_ACCESS_KEY=hunter2",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")

	// The file always has the key, so both of its values are covered.
	write(filepath.Join(dirs["config"], "config.yaml"), fmt.Sprintf(`dry-run: %t
backup:
  remote:
    endpoint: %q
    bucket: bucket
    region: us-east-1
    insecure: true
`, way == "configuration file", strings.TrimPrefix(server.URL, "http://")))

	write(filepath.Join(dirs["config"], "config", "agents.yaml"), "agents:\n  enabled: [claude]\n  preset: balanced\n")

	repo := filepath.Join(root, "repo")
	write(filepath.Join(repo, "devex-dotfiles.yaml"), "files:\n  - source: vimrc\n    destination: ~/.vimrc\n")
	write(filepath.Join(repo, "vimrc"), "set number\n")
	for _, args := range [][]string{{"init", "--quiet", "-b", "main"}, {"add", "."}, {"commit", "--quiet", "-m", "first"}} {
		cmd := exec.CommandContext(ctx, git, args...)
		cmd.Dir, cmd.Env = repo, h.env
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "git %v: %s", args, output)
	}

	write(filepath.Join(work, "template", "manifest.yaml"), "id: demo\nname: Demo\nversion: 1.0.0\n")
	write(filepath.Join(work, "template", "template.yaml"), "id: demo\nname: Demo\nversion: 1.0.0\n")
	write(filepath.Join(work, "import.yaml"), "configurations:\n  user:\n    system/git: {alias: {st: status}}\n")
	write(filepath.Join(work, "init.yaml"), "system: {git: {alias: {st: status}}}\n")
	for name, script := range plugins {
		if name == "tool-stackdetector" {
			continue // detect must not install it in a dry run
		}
		if name == "tool-old" { // a run updates it first
			script = strings.Replace(script, fmt.Sprintf(`"api_version":%d`, sdk.APIVersion), `"api_version":1`, 1)
		}
		plugin := filepath.Join(dirs["data"], "plugins", "devex-plugin-"+name)
		write(plugin, script)
		Expect(os.Chmod(plugin, 0o700)).To(Succeed())
	}
	_, err = testhelper.SeedProviderIndex(h.env)
	Expect(err).NotTo(HaveOccurred())

	setting := filepath.Join(dirs["config"], "config", "system", "git.yaml")
	write(setting, "alias: {co: checkout}\n")
	for _, args := range []string{
		"init --profile minimal --force",
		"config version update",
		"config backup create",
		"config environment init staging",
		"config version update",
		"config team sync " + repo,
		"template init",
		"template custom install ./template",
		"approval keygen --out approver.pem",
		"approval sign " + planDigest + " --key approver.pem --approver me --out approval.json",
	} {
		output, err := h.run(ctx, true, strings.Fields(args)...)
		Expect(err).NotTo(HaveOccurred(), "devex %s: %s", args, output)
	}
	write(setting, "alias: {co: switch}\n") // for a restore to put back

	digest := strings.Repeat("b", 64)
	write(filepath.Join(dirs["cache"], "artifacts", digest), "an installer")
	write(filepath.Join(dirs["cache"], "downloads", "older"), "a download")
	seedDryRunState(ctx, dirs["state"])

	var backups []struct{ ID, Type string }
	h.read(ctx, &backups, "config backup list --output json")
	var versions []struct{ Version string }
	h.read(ctx, &versions, "config version list --format json")
	var operations []struct{ ID, Operation string }
	h.read(ctx, &operations, "undo --list --format json")
	manual := slices.IndexFunc(backups, func(b struct{ ID, Type string }) bool { return b.Type == "manual" })
	first := slices.IndexFunc(operations, func(o struct{ ID, Operation string }) bool { return o.Operation == "init" })
	Expect(manual).NotTo(Equal(-1))
	Expect(first).NotTo(Equal(-1))
	Expect(len(versions)).To(BeNumerically(">", 1))
	h.values = strings.NewReplacer("{repo}", repo, "{bin}", bin, "{artifact}", digest,
		"{backup}", backups[manual].ID, "{older}", versions[1].Version, "{init}", operations[first].ID)
	write(filepath.Join(dirs["config"], "config", "migrations", "next.json"),
		`{"from_version":"`+versions[0].Version+`","to_version":"9.0.0","changes":[{"type":"modify","path":"system/git:alias","new_value":"x"}]}`)
	return h
}

func (h *dryRunHome) read(ctx context.Context, value any, args string) {
	GinkgoHelper()
	cmd := exec.CommandContext(ctx, h.binary, strings.Fields(args)...)
	cmd.Dir, cmd.Env = filepath.Join(h.root, "work"), h.env
	output, err := cmd.Output()
	Expect(err).NotTo(HaveOccurred())
	Expect(json.Unmarshal(output[max(0, bytes.IndexByte(output, '[')):], value)).To(Succeed(), "devex %s: %s", args, output)
}

// seedDryRunState records an installed application and a template run.
func seedDryRunState(ctx context.Context, dir string) {
	GinkgoHelper()
	db, err := datastore.NewSQLiteContext(ctx, filepath.Join(dir, "datastore.db"))
	Expect(err).NotTo(HaveOccurred())
	Expect(repository.NewRepository(db).AddApp("docker")).To(Succeed())
	Expect(db.Close()).To(Succeed())

	store, err := state.OpenBoltStore(filepath.Join(dir, "state.db"), 0o600)
	Expect(err).NotTo(HaveOccurred())
	done := time.Unix(200, 0)
	Expect(store.CreateRun(ctx, state.TemplateRun{
		ID: "run-1", TemplateID: "databases", TemplateVersion: "1.0.0", Action: templates.LifecycleInstall,
		Status: state.RunStatusSucceeded, StartedAt: time.Unix(100, 0), CompletedAt: &done,
	})).To(Succeed())
	Expect(store.UpsertResource(ctx, state.ManagedResource{
		ID: "resource-1", RunID: "run-1", TemplateID: "databases", StepID: "postgres", Type: "container",
		Name: "devex-postgres", ExternalID: "devex-postgres", CurrentState: state.ResourceStatePresent,
	})).To(Succeed())
	Expect(store.RecordOperation(ctx, state.OperationRecord{
		ID: "operation-1", RunID: "run-1", TemplateID: "databases", StepID: "postgres",
		Action: templates.LifecycleInstall, Status: state.OperationStatusSucceeded, StartedAt: time.Unix(100, 0),
	})).To(Succeed())
	Expect(store.Close()).To(Succeed())
}
