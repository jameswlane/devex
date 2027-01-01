package commands_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// exampleAppCommands take application names as arguments, and
// exampleCategoryCommands filter the catalog with --category or --categories.
var (
	exampleAppCommands      = []string{"devex install", "devex update", "devex upgrade", "devex add", "devex remove", "devex remote install"}
	exampleCategoryCommands = []string{"devex install", "devex update", "devex upgrade", "devex add", "devex uninstall", "devex status", "devex list"}
	exampleAppFlags         = []string{"app", "apps", "forget"}
	// exampleOtherNames are the names a docs page uses on purpose although the
	// catalog doesn't have them.
	exampleOtherNames = map[string][]string{
		"cli-reference/global-flags.mdx":    {"nonexistent-app"},          // shows the error
		"cli-reference/inventory.mdx":       {"then"},                     // prose in a comment
		"cli-reference/non-interactive.mdx": {"jq"},                       // defined in the page's devex.yaml
		"guides/automation.mdx":             {"non-existent-application"}, // tests the error
		"guides/plugin-authoring.mdx":       {"sample-widget"},            // defined in the page's config
		"guides/customization.mdx":          {"nvidia-driver"},            // defined in the page's example
		"guides/troubleshooting.mdx":        {"problematic-app", "app"},   // placeholders
	}
)

// catalogNames returns the application and category names that a documented
// command passes to the shipped catalog.
func (i docsInvocation) catalogNames() (apps, categories []string) {
	if i.synopsis {
		return nil, nil
	}
	root := commands.NewRootCmd("test", nil, config.CrossPlatformSettings{})
	args := make([]string, 0, len(i.words))
	placeholders := map[string]bool{}
	for _, word := range i.words {
		args = append(args, word.text)
		placeholders[word.text] = placeholders[word.text] || word.placeholder
	}
	cmd, rest, err := root.Find(args)
	if err != nil || cmd.ParseFlags(rest) != nil {
		return nil, nil // "shows only devex commands and flags that exist" reports it
	}
	changed := func(name string) bool { flag := cmd.Flags().Lookup(name); return flag != nil && flag.Changed }
	if changed("custom") || changed("template") {
		return nil, nil // names of the user's own tools and templates
	}
	values := func(name string) []string {
		if !changed(name) {
			return nil
		}
		return strings.Split(strings.Trim(cmd.Flags().Lookup(name).Value.String(), "[]"), ",")
	}
	if slices.Contains(exampleAppCommands, cmd.CommandPath()) {
		apps = append(apps, cmd.Flags().Args()...)
	}
	for _, name := range exampleAppFlags {
		apps = append(apps, values(name)...)
	}
	if slices.Contains(exampleCategoryCommands, cmd.CommandPath()) {
		categories = append(values("category"), values("categories")...)
	}
	// A shell variable stands for names that the reader's script sets.
	known := func(name string) bool { return placeholders[name] || strings.HasPrefix(name, "$") }
	return slices.DeleteFunc(apps, known), slices.DeleteFunc(categories, known)
}

var _ = Describe("Names in command examples (#1408)", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		defaults := config.CrossPlatformSettings{HomeDir: home}
		Expect(config.WriteDefaultConfig(defaults.GetConfigDir())).To(Succeed())
		var err error
		settings, err = config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
		// Parsing sets flags that viper reads; bind it to unset ones again.
		DeferCleanup(func() { commands.NewRootCmd("test", nil, config.CrossPlatformSettings{}) })
	})

	// The catalog is checked by name only: an application for another
	// platform is a valid example.
	misses := func(source, text string) (checked int, found []string) {
		text = strings.ReplaceAll(text, "\\\n", " ")
		for _, line := range strings.Split(text, "\n") {
			for _, invocation := range docsInvocations(line) {
				apps, categories := invocation.catalogNames()
				checked += len(apps) + len(categories)
				for _, name := range apps {
					if !slices.ContainsFunc(settings.GetAllApps(), func(app types.CrossPlatformApp) bool { return strings.EqualFold(app.Name, name) }) {
						found = append(found, fmt.Sprintf("%s: %s: no application %q", source, invocation, name))
					}
				}
				for _, name := range categories {
					if !slices.ContainsFunc(settings.GetAllApps(), func(app types.CrossPlatformApp) bool { return strings.EqualFold(app.Category, name) }) {
						found = append(found, fmt.Sprintf("%s: %s: no category %q", source, invocation, name))
					}
				}
			}
		}
		return checked, found
	}

	It("are in the shipped catalog", func() {
		var wrong []string
		checked := 0
		check := func(source, text string) {
			count, found := misses(source, text)
			checked += count
			wrong = append(wrong, found...)
		}
		var walk func(*cobra.Command)
		walk = func(cmd *cobra.Command) {
			check(cmd.CommandPath()+" --help", cmd.Long+"\n"+cmd.Example)
			for _, child := range cmd.Commands() {
				walk(child)
			}
		}
		walk(commands.NewRootCmd("test", nil, config.CrossPlatformSettings{}))
		Expect(checked).To(BeNumerically(">", 25), "found too few names in the command help")

		skill := path.Join("apps/cli/internal/agentskills/devex", "SKILL.md")
		data, err := os.ReadFile(filepath.Join(filepath.FromSlash(docsRepoRoot), filepath.FromSlash(skill)))
		Expect(err).NotTo(HaveOccurred())
		check(skill, string(data))
		for _, page := range slices.Concat(readDocsPages(docsHelpDir), readDocsPages(docsSiteDir)) {
			others := exampleOtherNames[strings.TrimPrefix(page.path, docsSiteDir+"/")]
			for _, line := range page.code {
				count, found := misses(fmt.Sprintf("%s:%d", page.path, line.number), line.content)
				checked += count
				for _, miss := range found {
					if !slices.ContainsFunc(others, func(name string) bool { return strings.HasSuffix(miss, fmt.Sprintf("no application %q", name)) }) {
						wrong = append(wrong, miss)
					}
				}
			}
		}
		if len(wrong) > 0 {
			Fail(fmt.Sprintf("%d examples name something the catalog doesn't have:\n%s", len(wrong), strings.Join(wrong, "\n")))
		}
	})

	DescribeTable("reports a wrong name", func(line string, wrong ...string) {
		_, found := misses("test", line)
		Expect(found).To(HaveLen(len(wrong)))
		for i, name := range wrong {
			Expect(found[i]).To(HaveSuffix(name))
		}
	},
		Entry("application", "devex install docker git vscode", `no application "vscode"`),
		Entry("categories", "devex install --categories development,Databases", `no category "development"`),
		Entry("application flag", `devex uninstall --apps "git,nope"`, `no application "nope"`),
		Entry("continued line", "devex install git \\\n  nope", `no application "nope"`),
		Entry("placeholder", "devex install <app>"),
		Entry("shell variable", `devex install "$app"`),
		Entry("custom tool", "devex add mytool --custom"),
	)

	DescribeTable("resolve in every install example", func(info platform.DetectionResult) {
		DeferCleanup(types.PinCatalogOSForTesting(info.OS))
		DeferCleanup(types.PinCatalogPlatformForTesting(info))
		resolved := 0
		for _, line := range strings.Split(commands.NewInstallCmdWithPluginProvider(nil, config.CrossPlatformSettings{}, nil).Example, "\n") {
			for _, invocation := range docsInvocations(line) {
				apps, categories := invocation.catalogNames()
				resolved += len(apps) + len(categories)
				if len(apps) > 0 {
					_, err := agentapi.ResolveAppsByName(settings, apps)
					Expect(err).NotTo(HaveOccurred(), invocation.String())
				}
				if len(categories) > 0 {
					_, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{Categories: categories})
					Expect(err).NotTo(HaveOccurred(), invocation.String())
				}
			}
		}
		Expect(resolved).To(BeNumerically(">", 3))
	},
		Entry("on Linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}),
		Entry("on macOS", platform.DetectionResult{OS: "darwin", Architecture: "arm64"}),
		Entry("on Windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"}),
	)

	DescribeTable("complete in the maintenance examples", func(action string, info platform.DetectionResult) {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting(info.OS))
		DeferCleanup(types.PinCatalogPlatformForTesting(info))
		DeferCleanup(viper.Reset)
		example := func() string {
			cmd, _, err := commands.NewRootCmd("test", nil, settings).Find([]string{action})
			Expect(err).NotTo(HaveOccurred())
			return cmd.Example
		}()
		ran := 0
		for _, line := range strings.Split(example, "\n") {
			for _, invocation := range docsInvocations(line) {
				if apps, categories := invocation.catalogNames(); len(apps)+len(categories) == 0 {
					continue
				}
				var out bytes.Buffer
				viper.Reset()
				cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
				cmd.SetOut(&out)
				cmd.SetErr(&out)
				args := []string{"--dry-run"}
				for _, word := range invocation.words {
					args = append(args, word.text)
				}
				cmd.SetArgs(args)
				Expect(cmd.Execute()).To(Succeed(), "%s\n%s", invocation, &out)
				ran++
			}
		}
		Expect(ran).To(Equal(2))
	},
		Entry("update on Linux", "update", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}),
		Entry("upgrade on Linux", "upgrade", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}),
		Entry("upgrade on macOS", "upgrade", platform.DetectionResult{OS: "darwin", Architecture: "arm64"}),
		Entry("upgrade on Windows", "upgrade", platform.DetectionResult{OS: "windows", Architecture: "amd64"}),
	)
})
