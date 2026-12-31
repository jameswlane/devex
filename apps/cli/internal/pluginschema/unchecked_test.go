package pluginschema_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
)

var _ = Describe("UncheckedChecker", func() {
	const reason = "not checked: test checker never runs plugins"

	var (
		ctx     context.Context
		checker *pluginschema.UncheckedChecker
	)

	BeforeEach(func() {
		ctx = context.Background()
		checker = pluginschema.NewUncheckedChecker(reason)
	})

	It("signals that every user plugin section must be reported", func() {
		Expect(checker.ReportAllUnvalidated()).To(BeTrue())
	})

	It("reports plugin settings blocks as unvalidated with the configured reason", func() {
		findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
			"package-manager-brew": {"cask": true},
		})
		Expect(findings).To(ConsistOf(pluginschema.Finding{
			Plugin:      "package-manager-brew",
			File:        "plugins.yaml",
			Field:       "plugins.package-manager-brew",
			Message:     reason,
			Unvalidated: true,
		}))
	})

	It("reports provider sections as unvalidated with the configured reason", func() {
		findings := checker.CheckProviderSection(ctx, "ee.yaml", "ee", "install[0].apt", "apt", map[string]any{"packages": []string{"ee"}})
		Expect(findings).To(ConsistOf(pluginschema.Finding{
			Plugin:      "package-manager-apt",
			File:        "ee.yaml",
			App:         "ee",
			Field:       "install[0].apt",
			Message:     reason,
			Unvalidated: true,
		}))
		Expect(checker.CheckProviderSection(ctx, "ee.yaml", "ee", "install[0].apt", "apt", nil)).To(BeEmpty())
	})

	It("reports plugin commands with flags as unvalidated, ignores flagless ones, and still rejects unparseable flags", func() {
		Expect(checker.CheckPluginCommand(ctx, "app.yaml", "Demo", "install[0].plugin.packages", "package-manager-docker ensure-installed")).To(BeEmpty())

		flagged := checker.CheckPluginCommand(ctx, "app.yaml", "Demo", "install[0].plugin.packages", "package-manager-docker ensure-installed --add-user")
		Expect(flagged).To(ConsistOf(pluginschema.Finding{
			Plugin:      "package-manager-docker",
			File:        "app.yaml",
			App:         "Demo",
			Field:       "install[0].plugin.packages",
			Message:     reason,
			Unvalidated: true,
		}))

		bad := checker.CheckPluginCommand(ctx, "app.yaml", "Demo", "install[0].plugin.packages", "package-manager-docker ensure-installed --scope=bogus")
		Expect(bad).To(HaveLen(1))
		Expect(bad[0].Unvalidated).To(BeFalse())
		Expect(bad[0].Message).To(ContainSubstring("invalid --scope"))
	})
})
