package agentapi_test

import (
	"context"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Proposed application conflicts (#179)", func() {
	const (
		alpha   = "alpha"
		beta    = "beta"
		tool    = "missing-tool"
		pkg     = "package-b"
		shared  = "~/.sharedrc"
		other   = "other-source"
		channel = "snap"
		key     = "conflict_choices"
	)
	ctx := context.Background()
	var s config.CrossPlatformSettings
	var r agentapi.PlanRequest
	var a, b *types.CrossPlatformApp
	app := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Test", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: types.ProviderConfig([]string{name}, nil)}}}
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}))
		s = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{app(alpha), app(beta), app(tool)}}
		a, b = &s.ApplicationOverrides[0], &s.ApplicationOverrides[1]
		a.Conflicts = []string{"BETA"}
		r = agentapi.PlanRequest{Names: []string{alpha, beta}, Repo: mocks.NewMockRepository()}
	})
	options := func() []agentapi.Resolution {
		GinkgoHelper()
		plan, questions, err := agentapi.PendingSelection(ctx, s, r)
		Expect(err).NotTo(HaveOccurred())
		Expect(questions).To(HaveLen(1))
		answers := r.Options(ctx, s, plan, questions[0]).Options
		if questions[0].File != "" {
			Expect(answers).To(HaveLen(len(questions[0].Apps)))
		}
		return answers
	}
	selectPlan := func() agentapi.SelectionResult {
		GinkgoHelper()
		p, err := agentapi.SelectApplicationsWithWarnings(ctx, s, r)
		Expect(err).NotTo(HaveOccurred())
		return p
	}
	DescribeTable("replans either choice and drops unused dependencies", func(index int, keep, omit string) {
		b.DependsOn = []string{tool}
		choices := options()
		Expect(choices).To(HaveLen(2))
		Expect(choices[0].Effect).To(ContainSubstring("leave out " + tool))
		r = r.WithResolution(choices[index])
		p := selectPlan()
		Expect(p.Apps).To(ContainElement(HaveField("Name", keep)))
		Expect(p.Apps).NotTo(ContainElement(HaveField("Name", omit)))
		Expect(p.Warnings).To(ContainElement(ContainSubstring("Left out " + omit)))
	}, Entry("keep first", 0, alpha, beta), Entry("keep second", 1, beta, alpha))
	It("reports the remaining writer when an app choice also settles a file", func() {
		a.ConfigFiles = []types.ConfigFile{{Source: alpha, Destination: shared}}
		b.ConfigFiles = []types.ConfigFile{{Source: beta, Destination: shared}}
		plan, questions, err := agentapi.PendingSelection(ctx, s, r)
		Expect(err).NotTo(HaveOccurred())
		Expect(questions).To(HaveLen(2))
		answers := r.Options(ctx, s, plan, questions[0]).Options
		Expect(answers).To(HaveLen(2))
		Expect(answers[0].Effect).To(ContainSubstring("use alpha's copy of " + shared))
		Expect(answers[1].Effect).To(ContainSubstring("use beta's copy of " + shared))
	})
	It("checks only the selected packages and shows a channel's added dependency", func() {
		a.Conflicts = []string{pkg}
		b.Install[0].Config = types.ProviderConfig([]string{"one", pkg}, nil)
		b.Install = append(b.Install, types.InstallOption{Provider: channel, DependsOn: []string{tool}, Config: types.ProviderConfig([]string{"compatible"}, nil)})
		choices := options()
		Expect(choices).To(HaveLen(3))
		Expect(choices[2].Effect).To(SatisfyAll(ContainSubstring("switch beta from apt to snap"), ContainSubstring("add "+tool)))
		r = r.WithResolution(choices[2])
		Expect(selectPlan().Apps).To(HaveLen(3))
		Expect(b.SelectedChannel()).To(Equal("apt"))
		Expect(viper.GetStringMapString("channels")).To(BeEmpty())
	})
	It("does not offer leaving out a shared prerequisite or either of two required apps", func() {
		s.ApplicationOverrides[2].DependsOn = []string{alpha, beta}
		r.Names = []string{tool}
		Expect(options()).To(BeEmpty())
		_, err := agentapi.PlanInstall(ctx, s, r)
		Expect(err).To(MatchError(ContainSubstring("No valid choice")))
		r.Choices = []channels.ConflictChoice{{Keep: alpha, LeaveOut: beta}}
		_, _, err = agentapi.SelectApplications(ctx, s, r)
		Expect(err).To(MatchError(ContainSubstring("cannot keep alpha and leave out beta")))
	})
	It("refuses a chosen pair with exact YAML and keeps unrelated requests valid", func() {
		viper.Set("applications", r.Names)
		r.Names = []string{alpha}
		Expect(selectPlan().Apps).To(HaveLen(1))
		r.Names = nil
		_, err := agentapi.ResolveExecution(ctx, s, r, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
		Expect(err).To(MatchError(SatisfyAll(ContainSubstring(channels.UserConfigPath(s.HomeDir)), ContainSubstring(`conflict_choices: [{keep: "alpha", leave_out: "beta"}]`))))
		viper.Set(key, []any{map[string]any{"keep": "ALPHA", "leave_out": "Beta"}})
		Expect(selectPlan().Apps).To(HaveLen(1))
		r.Categories = []string{"Test"}
		Expect(selectPlan().Apps).To(HaveLen(2))
		r.Names = []string{beta}
		r.Categories = nil
		Expect(selectPlan().Apps).To(HaveLen(1))
	})
	It("lets a later choice take the application that an earlier choice keeps", func() {
		const gamma = "gamma"
		s.ApplicationOverrides = append(s.ApplicationOverrides, app(gamma))
		s.ApplicationOverrides[1].Conflicts = []string{gamma}
		s.ApplicationOverrides[2].DependsOn = []string{alpha}
		r.Names = []string{tool, beta, gamma}
		r.Choices = []channels.ConflictChoice{{Keep: beta, LeaveOut: gamma}}
		choices := options()
		Expect(choices).To(HaveLen(1))
		r = r.WithResolution(choices[0])
		Expect(selectPlan().Apps).To(ConsistOf(HaveField("Name", tool), HaveField("Name", alpha), HaveField("Name", gamma)))
	})
	It("ignores a choice whose kept application was only needed by the one left out", func() {
		b.DependsOn = []string{tool}
		r.Names = []string{beta}
		r.Choices = []channels.ConflictChoice{{Keep: tool, LeaveOut: beta}}
		Expect(selectPlan().Apps).To(HaveLen(2))
	})
	It("checks rollback channels only for the retained apps", func() {
		r.RefuseChannelSwitch = true
		b.Install = append(b.Install, types.InstallOption{Provider: channel, Config: types.ProviderConfig([]string{beta}, nil)})
		Expect(r.Repo.Set(inventory.ReceiptKey(beta), `{"channel":"snap","manager":"snap"}`)).To(Succeed())
		r.AppChannels = map[string]string{beta: "apt"}
		_, err := agentapi.SelectApplicationsWithWarnings(ctx, s, r)
		Expect(err).To(HaveOccurred())
		r.Choices = []channels.ConflictChoice{{Keep: alpha, LeaveOut: beta}}
		Expect(selectPlan().Apps).To(ConsistOf(HaveField("Name", alpha)))
	})
	It("preserves a clean digest when no saved answer applies", func() {
		r.Names = []string{alpha}
		snapshot := func() agentapi.ExecutionSnapshot {
			p, err := agentapi.ResolveExecution(ctx, s, r, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())
			return p
		}
		first := snapshot()
		viper.Set(key, []any{map[string]any{"keep": alpha, "leave_out": beta}})
		Expect(snapshot().Digest).To(Equal(first.Digest))
	})
	Context("shared destinations", func() {
		BeforeEach(func() {
			a.Conflicts = nil
			a.ConfigFiles = []types.ConfigFile{{Source: "first-source", Destination: shared}}
			b.Hooks.PostInstall = []types.InstallCommand{{Copy: &types.CopyCommand{Source: other, Destination: filepath.Join(s.HomeDir, ".sharedrc")}}}
		})
		It("warns and preserves both writes without a choice", func() {
			result := selectPlan()
			Expect(result.Warnings).To(ContainElement(SatisfyAll(ContainSubstring("last copy (beta)"), ContainSubstring(key), ContainSubstring(shared))))
			Expect(result.Apps[1].SelectedOption().Hooks.PostInstall).To(HaveLen(1))
			b.Hooks.PostInstall[0].Copy.Source = a.ConfigFiles[0].Source
			Expect(selectPlan().Warnings).To(BeEmpty())
		})
		DescribeTable("keeps exactly one source and leaves the catalog alone", func(i int) {
			r = r.WithResolution(options()[i])
			plan := selectPlan()
			Expect(len(plan.Apps[0].SelectedOption().ConfigFiles)).To(Equal(1 - i))
			Expect(len(plan.Apps[1].SelectedOption().Hooks.PostInstall)).To(Equal(i))
			Expect(a.ConfigFiles).To(HaveLen(1))
			Expect(b.Hooks.PostInstall).To(HaveLen(1))
		}, Entry("config file", 0), Entry("copy hook", 1))
		It("also protects the recorded owner's file when only the other app is requested", func() {
			r = r.WithResolution(options()[0])
			r.Names = []string{beta}
			Expect(selectPlan().Apps[0].SelectedOption().Hooks.PostInstall).To(HaveLen(1))
			Expect(r.Repo.Set(inventory.ReceiptKey(alpha), `{"channel":"apt","manager":"apt"}`)).To(Succeed())
			Expect(selectPlan().Apps[0].SelectedOption().Hooks.PostInstall).To(BeEmpty())
		})
		It("keeps the other copy when the chosen application was installed through a channel without the file", func() {
			a.Install[0].ConfigFiles, a.ConfigFiles = a.ConfigFiles, nil
			a.Install = append(a.Install, types.InstallOption{Provider: channel, Config: types.ProviderConfig([]string{alpha}, nil)})
			r = r.WithResolution(options()[0])
			r.Names = []string{beta}
			Expect(r.Repo.Set(inventory.ReceiptKey(alpha), `{"channel":"snap","manager":"snap"}`)).To(Succeed())
			Expect(selectPlan().Apps[0].SelectedOption().Hooks.PostInstall).To(HaveLen(1))
		})
		It("keeps the other copy when the chosen application doesn't write the file through its channel", func() {
			a.ConfigFiles = nil
			a.Install[0].ConfigFiles = []types.ConfigFile{{Source: "first-source", Destination: shared}}
			a.Install = append(a.Install, types.InstallOption{Provider: channel, Config: types.ProviderConfig([]string{alpha}, nil)})
			r = r.WithResolution(options()[0])
			Expect(selectPlan().Apps[1].SelectedOption().Hooks.PostInstall).To(BeEmpty())
			r.AppChannels = map[string]string{alpha: channel}
			Expect(selectPlan().Apps[1].SelectedOption().Hooks.PostInstall).To(HaveLen(1))
		})
		Context("when one copy belongs to a theme", func() {
			const night = "Night"
			BeforeEach(func() {
				for _, name := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
					GinkgoT().Setenv(name, "")
				}
				b.Hooks = types.Hooks{}
				b.Themes = []types.Theme{{Name: "Day"}, {Name: night, Files: []types.ConfigFile{{Source: other, Destination: shared}}}}
			})
			DescribeTable("filters it without changing shared theme slices", func(setting string) {
				Expect(r.Repo.Set(setting, night)).To(Succeed())
				r = r.WithResolution(options()[0])
				Expect(selectPlan().Apps[1].SelectedOption().Themes[1].Files).To(BeEmpty())
				Expect(b.Themes[1].Files).To(HaveLen(1))
			}, Entry("global theme", "global_theme"), Entry("theme applied before", "app_theme_"+beta))
			It("lets the theme replace the other copy only in a run that applies it", func() {
				Expect(r.Repo.Set("global_theme", night)).To(Succeed())
				r = r.WithResolution(options()[1])
				Expect(selectPlan().Apps[0].SelectedOption().ConfigFiles).To(BeEmpty())
				viper.Set("non-interactive", true)
				Expect(selectPlan().Apps[0].SelectedOption().ConfigFiles).To(HaveLen(1))
				viper.Set("non-interactive", false)
				Expect(r.Repo.Set("global_theme", "Day")).To(Succeed())
				plan := selectPlan()
				Expect(plan.Apps[0].SelectedOption().ConfigFiles).To(HaveLen(1))
				Expect(plan.Warnings).To(BeEmpty())
			})
		})
		It("skips a config-only app left with no action", func() {
			a.Install = []types.InstallOption{{Provider: types.InstallMethodConfig}}
			choices := options()
			Expect(choices[1].Effect).To(ContainSubstring("leave out alpha"))
			r = r.WithResolution(choices[1])
			a.DependsOn = []string{tool}
			Expect(selectPlan().Apps).To(ConsistOf(HaveField("Name", beta)))
			Expect(selectPlan().Warnings).To(ContainElement(ContainSubstring("Skipped alpha")))
		})
		It("plans an application whose only prerequisite is a config-only app left with no action", func() {
			a.Install = []types.InstallOption{{Provider: types.InstallMethodConfig}}
			s.ApplicationOverrides[2].DependsOn = []string{alpha}
			r.Names = []string{tool, beta}
			r = r.WithResolution(options()[1])
			plan, err := agentapi.PlanInstall(ctx, s, r)
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(ConsistOf(tool, beta))
			Expect(plan.Warnings).To(ContainElement(ContainSubstring("Skipped alpha")))
		})
	})
	It("reports only conflicts when it checks the configured selection", func() {
		Expect(agentapi.CheckConfiguredSelection(ctx, s)).To(MatchError(ContainSubstring("alpha conflicts with beta")))
		viper.Set("channels", map[string]string{alpha: "nowhere"})
		Expect(agentapi.CheckConfiguredSelection(ctx, s)).To(Succeed())
		viper.Reset()
		file := filepath.Join(s.HomeDir, "stack-only.yaml")
		viper.SetConfigFile(file)
		viper.Set("config", file)
		Expect(agentapi.CheckConfiguredSelection(ctx, s)).To(Succeed())
		viper.Set("applications", []any{"unknown-name"})
		Expect(agentapi.CheckConfiguredSelection(ctx, s)).To(MatchError(ContainSubstring("unknown-name")))
	})
	DescribeTable("rejects malformed choices", func(raw string) {
		viper.SetConfigType("yaml")
		Expect(viper.ReadConfig(strings.NewReader(key + ": " + raw))).To(Succeed())
		_, _, err := agentapi.SelectApplications(ctx, s, r)
		Expect(err).To(MatchError(ContainSubstring(key)))
	}, Entry("null", "null"), Entry("mapping", "{keep: x}"), Entry("same name", "[{keep: a, leave_out: A}]"), Entry("wrong type", "[{keep: a, file: 42}]"), Entry("unknown key", "[{keep: a, omit: b}]"), Entry("duplicate", "[{keep: x, file: x}, {keep: y, file: x}]"))
})
