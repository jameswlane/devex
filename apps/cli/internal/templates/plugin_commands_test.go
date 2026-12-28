package templates_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/assets"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// shippedStep is one plugin call that a starter template or a catalog plugin
// step sends.
type shippedStep struct {
	plugin, command, source string
	args                    []string
}

// readOnlyCommands are queries: a dry run does not stop them from asking the
// host, which may not have the manager installed.
var readOnlyCommands = map[string]bool{sdk.CommandIsInstalled: true, sdk.CommandList: true, "status": true}

// placeholderFor is a resource identifier the plugin accepts in place of a
// template expression: Flatpak needs a reverse-DNS application ID.
func placeholderFor(plugin string) string {
	switch plugin {
	case "package-manager-flatpak":
		return "org.devex.Test"
	case "package-manager-docker":
		// Valid as a container name, an image tag and a port.
		return "8080"
	}
	return "devex-test"
}

var templateExpression = regexp.MustCompile(`\{\{[^}]*\}\}`)

// shippedPluginSteps collects every plugin call that a starter template or a
// catalog plugin step sends. Template expressions become a fixed placeholder.
func shippedPluginSteps() []shippedStep {
	var steps []shippedStep
	var walk func(node any, source string)
	walk = func(node any, source string) {
		switch typed := node.(type) {
		case map[string]any:
			step, ok := typed["plugin"].(map[string]any)
			name, _ := step["name"].(string)
			if app, isApp := typed["app"].(map[string]any); isApp {
				// An app step runs its installer's plugin, install by default.
				if installer, _ := app["installer"].(string); installer != "" {
					step, ok, name = app, true, "package-manager-"+installer
					if _, set := app["command"]; !set {
						app["command"] = "install"
					}
				}
			}
			if ok {
				command, _ := step["command"].(string)
				if name != "" && command != "" {
					var args []string
					if raw, ok := step["args"].([]any); ok {
						for _, arg := range raw {
							text, _ := arg.(string)
							args = append(args, templateExpression.ReplaceAllString(text, placeholderFor(name)))
						}
					}
					steps = append(steps, shippedStep{plugin: name, command: command, args: args, source: source})
				}
			}
			for _, key := range []string{"install_command", "uninstall_command"} {
				command, _ := typed[key].(string)
				if command == "" || (typed["install_method"] != types.InstallMethodPlugin && !pluginStepCommand(command)) {
					continue
				}
				plugin, args, err := types.ParsePluginCommand(command)
				Expect(err).NotTo(HaveOccurred(), "%s: %s", source, command)
				steps = append(steps, shippedStep{plugin: plugin, command: args[0], args: args[1:], source: source})
			}
			for _, value := range typed {
				walk(value, source)
			}
		case []any:
			for _, value := range typed {
				walk(value, source)
			}
		}
	}

	load := func(fsys fs.FS, root, label string) {
		Expect(fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || (!strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml")) {
				return err
			}
			data, err := fs.ReadFile(fsys, path)
			if err != nil {
				return err
			}
			var doc any
			if err := yaml.Unmarshal(data, &doc); err != nil {
				return err
			}
			walk(doc, label+"/"+path)
			return nil
		})).To(Succeed())
	}
	load(assets.Templates, ".", "assets/templates")
	load(os.DirFS(filepath.Join("..", "..", "config")), "applications", "config")
	return steps
}

// pluginStepCommand reports whether an uninstall_command names a plugin step,
// such as "package-manager-docker@0.1.10 remove-engine".
func pluginStepCommand(command string) bool {
	for _, prefix := range []string{"package-manager-", "tool-", "system-", "desktop-"} {
		if strings.HasPrefix(command, prefix) {
			return true
		}
	}
	return false
}

var _ = Describe("Shipped plugin commands", func() {
	It("only sends requests that each protocol v2 plugin declares and accepts in a dry run", func() {
		steps := shippedPluginSteps()
		byPlugin := map[string][]shippedStep{}
		for _, step := range steps {
			byPlugin[step.plugin] = append(byPlugin[step.plugin], step)
		}
		Expect(byPlugin).To(HaveKey("package-manager-docker"))
		Expect(byPlugin).To(HaveKey("package-manager-mise"))
		appSteps := 0
		for _, step := range byPlugin["package-manager-docker"] {
			if step.command == "install" {
				appSteps++
			}
		}
		Expect(appSteps).To(BeNumerically(">", 0), "app steps are checked too")

		plugins := make([]string, 0, len(byPlugin))
		for plugin := range byPlugin {
			plugins = append(plugins, plugin)
		}
		sort.Strings(plugins)

		// A dry run must not touch the host, so keep it away from the real home.
		runEnv := []string{"HOME=" + GinkgoT().TempDir()}
		binDir := testhost.TempDir(GinkgoT())
		for _, plugin := range plugins {
			source := filepath.Join("..", "..", "..", "..", "packages", plugin)
			Expect(source).To(BeADirectory(), "plugin %s has no source directory", plugin)
			binary := filepath.Join(binDir, plugin)
			if runtime.GOOS == "windows" {
				binary += ".exe"
			}
			build := exec.CommandContext(context.Background(), "go", "build", "-o", binary, ".")
			build.Dir = source
			output, err := build.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "build %s: %s", plugin, output)

			infoOutput, err := exec.CommandContext(context.Background(), binary, "--plugin-info").Output()
			Expect(err).NotTo(HaveOccurred(), "%s --plugin-info", plugin)
			var info sdk.PluginInfo
			Expect(json.Unmarshal(infoOutput, &info)).To(Succeed())
			Expect(info.APIVersion).To(Equal(sdk.APIVersion), "%s api_version", plugin)

			declared := map[string]bool{}
			for _, command := range info.Commands {
				declared[command.Name] = true
			}
			for _, step := range byPlugin[plugin] {
				Expect(declared).To(HaveKey(step.command), "%s does not declare %q, sent by %s", plugin, step.command, step.source)

				req, err := sdk.RequestFromArgs(step.command, step.args)
				Expect(err).NotTo(HaveOccurred(), "%s %s %v (%s)", plugin, step.command, step.args, step.source)
				if readOnlyCommands[step.command] || runtime.GOOS != "linux" {
					// A query answers from the host even in a dry run, and the
					// shipped steps target Linux, so other hosts stop at the
					// manifest and request checks.
					continue
				}
				req.Options.DryRun = true
				_, err = sdk.RunBinary(context.Background(), binary, req, nil, sdk.PluginRunOptions{Env: runEnv})
				if err != nil && plugin == "package-manager-docker" && step.command == sdk.CommandEnsureInstalled &&
					strings.Contains(err.Error(), "docker engine on Debian and Ubuntu is installed through the apt provider") {
					// On Debian/Ubuntu without Docker installed yet, the preceding
					// docker-catalog step owns installation via package-manager-apt,
					// so ensure-installed intentionally refuses a fresh engine install.
					continue
				}
				Expect(err).NotTo(HaveOccurred(), "dry run of %s %s %v (%s)", plugin, step.command, step.args, step.source)
			}
		}
	})
})
