package setup

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var testANSIPattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

func stripTestANSI(s string) string {
	return testANSIPattern.ReplaceAllString(s, "")
}

func stripWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func assertBounds(view string, maxWidth, maxHeight int) {
	GinkgoHelper()
	lines := strings.Split(view, "\n")
	Expect(len(lines)).To(BeNumerically("<=", maxHeight), "view exceeded %d rows (got %d):\n%s", maxHeight, len(lines), view)
	for i, line := range lines {
		w := lipgloss.Width(line)
		Expect(w).To(BeNumerically("<=", maxWidth), "line %d exceeded %d columns (got %d): %q", i, maxWidth, w, stripTestANSI(line))
	}
}

func plainLines(view string) []string {
	lines := strings.Split(view, "\n")
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = stripTestANSI(line)
	}
	return out
}

func normalizeCursorPrefix(line string) string {
	// Cursor lines swap leading spaces for "> " or ">  " depending on step.
	if rest, ok := strings.CutPrefix(line, ">  "); ok {
		return "  " + rest
	}
	if rest, ok := strings.CutPrefix(line, "> "); ok {
		return "  " + rest
	}
	return line
}

func recordLines(seen map[string]bool, view string) {
	for _, line := range plainLines(view) {
		seen[line] = true
		seen[normalizeCursorPrefix(line)] = true
	}
}

func expectedWrappedPlainLines(m *SetupModel, width int) []string {
	prevW, prevH := m.width, m.height
	m.width, m.height = width, 0
	lines := plainLines(m.View().Content)
	m.width, m.height = prevW, prevH
	return lines
}

func sendKeySetup(m *SetupModel, key tea.KeyPressMsg) *SetupModel {
	updated, _ := m.Update(key)
	return updated.(*SetupModel)
}

func sendKeyDynamic(m *DynamicSetupModel, key tea.KeyPressMsg) *DynamicSetupModel {
	updated, _ := m.Update(key)
	return updated.(*DynamicSetupModel)
}

var _ = Describe("Setup viewport wrapping and scrolling (#1300)", func() {
	var (
		home     string
		settings config.CrossPlatformSettings
		ubuntu   platform.DetectionResult
	)

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)

		ubuntu = platform.DetectionResult{
			OS:           "linux",
			Distribution: "ubuntu",
			Version:      "24.04",
			DesktopEnv:   "gnome",
			Architecture: "amd64",
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))

		origCheck := installedAppsCheck
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }
		DeferCleanup(func() { installedAppsCheck = origCheck })

		base := config.CrossPlatformSettings{HomeDir: home}
		Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())
		var err error
		settings, err = config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
	})

	newShippedModel := func() *SetupModel {
		m := NewSetupModel(mocks.NewMockRepository(), settings, ubuntu)
		m.system.hasDesktop = true
		m.git.gitFullName = "Ada Lovelace"
		m.git.gitEmail = "ada@example.com"
		if len(m.system.languages) > 0 {
			m.selections.selectedLangs[0] = true
		}
		if len(m.system.databases) > 0 {
			m.selections.selectedDBs[0] = true
		}
		if len(m.system.aiAgentApps) > 0 {
			m.selections.selectedAIAgents[m.system.aiAgentApps[0].Name] = true
		}
		m.plugins.pluginStatuses = []PluginStatus{
			{Name: "package-manager-apt", Status: "success"},
			{Name: "package-manager-mise", Status: "error", Error: "checksum verification failed while downloading release archive from https://registry.devex.sh/plugins/package-manager-mise-v1.0.0-linux-amd64.tar.gz"},
			{Name: "tool-git", Status: "error", Error: "network timeout connecting to https://registry.devex.sh/v1/plugins/tool-git"},
		}
		m.installation.hasErrors = true
		m.installation.installErrors = []string{
			"failed to install example-long-application: exit status 1 with a long diagnostic message that exceeds eighty terminal columns by quite a lot",
		}
		return m
	}

	Describe("80x24 traversal with shipped catalog", func() {
		verifyStepAt80x24 := func(step int, prepare func(*SetupModel)) {
			GinkgoHelper()

			// 1) Pressing only Down shows every wrapped line and Up returns to the top.
			m := newShippedModel()
			m.step = step
			m.cursor = 0
			if prepare != nil {
				prepare(m)
			}
			expected := expectedWrappedPlainLines(m, 80)

			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*SetupModel)
			topView := m.View().Content
			assertBounds(topView, 80, 24)

			seenDown := map[string]bool{}
			recordLines(seenDown, topView)
			prev := topView
			for range 600 {
				m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyDown})
				view := m.View().Content
				assertBounds(view, 80, 24)
				recordLines(seenDown, view)
				if view == prev {
					break
				}
				prev = view
			}

			// Desktop apps and AI agents replace the single description line as the
			// cursor moves, so app 0's description changes once Down leaves row 0.
			dynamicDesc := ""
			switch step {
			case StepDesktopApps:
				if apps := m.desktopAppEntries(); len(apps) > 0 {
					dynamicDesc = apps[0].Description
				}
			case StepAIAgents:
				if apps := m.aiAgentEntries(); len(apps) > 0 {
					dynamicDesc = apps[0].Description
				}
			}
			for _, line := range expected {
				if strings.TrimSpace(line) == "" {
					continue
				}
				if dynamicDesc != "" && strings.Contains(dynamicDesc, strings.TrimSpace(line)) {
					continue
				}
				Expect(seenDown).To(HaveKey(normalizeCursorPrefix(line)), "step %d: line never shown with Down: %q", step, line)
			}

			returnedTop := m.View().Content == topView
			for range 600 {
				if returnedTop {
					break
				}
				m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyUp})
				view := m.View().Content
				assertBounds(view, 80, 24)
				if view == topView {
					returnedTop = true
					break
				}
			}
			Expect(returnedTop).To(BeTrue(), "step %d: Up did not return to top view", step)

			// 2) Pressing only PgDn shows every wrapped line and Up returns to the top.
			m = newShippedModel()
			m.step = step
			m.cursor = 0
			if prepare != nil {
				prepare(m)
			}
			updated, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*SetupModel)
			topView = m.View().Content
			assertBounds(topView, 80, 24)

			seenPgDn := map[string]bool{}
			recordLines(seenPgDn, topView)
			prev = topView
			for range 200 {
				m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyPgDown})
				view := m.View().Content
				assertBounds(view, 80, 24)
				recordLines(seenPgDn, view)
				if view == prev {
					break
				}
				prev = view
			}
			for _, line := range expected {
				if strings.TrimSpace(line) == "" {
					continue
				}
				Expect(seenPgDn).To(HaveKey(line), "step %d: line never shown with PgDn: %q", step, line)
			}

			returnedTop = m.View().Content == topView
			for range 600 {
				if returnedTop {
					break
				}
				m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyUp})
				view := m.View().Content
				assertBounds(view, 80, 24)
				if view == topView {
					returnedTop = true
					break
				}
			}
			Expect(returnedTop).To(BeTrue(), "step %d: Up after PgDn did not return to top view", step)
		}

		It("shows every wrapped line of Confirmation with Down and PgDn and returns to top with Up", func() {
			verifyStepAt80x24(StepConfirmation, func(m *SetupModel) {
				m.refreshInstalledApps()
			})
		})

		It("keeps every setup step within 80x24 and reaches every line via Down, PgDn, and Up", func() {
			steps := []int{
				StepSystemOverview,
				StepPluginInstall,
				StepStack,
				StepDesktopApps,
				StepLanguages,
				StepDatabases,
				StepAIAgents,
				StepAIAgentPreset,
				StepShell,
				StepOhMyZsh,
				StepTheme,
				StepGitConfig,
				StepConfirmation,
				StepInstalling,
				StepComplete,
			}
			for _, step := range steps {
				verifyStepAt80x24(step, func(m *SetupModel) {
					if step == StepConfirmation {
						m.refreshInstalledApps()
					}
					if step == StepAIAgentPreset && !m.hasSelectedHarnessAgent() {
						m.selections.selectedAIAgents["Claude Code"] = true
					}
				})
			}
		})

		It("scrolls a custom dynamic flow with 40 options at 80x24 with Down, PgDn, and Up", func() {
			opts := make([]types.QuestionOption, 40)
			for i := range opts {
				opts[i] = types.QuestionOption{
					Label:       fmt.Sprintf("Option %02d — install developer package number %02d with a long descriptive label", i+1, i+1),
					Value:       fmt.Sprintf("opt-%02d", i+1),
					Description: fmt.Sprintf("Detailed description for option %02d explaining what it configures", i+1),
				}
			}
			cfg := &types.SetupConfig{
				Metadata: types.SetupMetadata{Name: "custom", Version: "1.0.0"},
				Steps: []types.SetupStep{{
					ID:          "pick",
					Title:       "Pick Custom Options",
					Description: "Select any of the 40 options below.",
					Type:        types.StepTypeQuestion,
					Question: &types.Question{
						Type:     types.QuestionTypeMultiSelect,
						Prompt:   "Choose options:",
						Variable: "choices",
						Options:  opts,
					},
				}},
			}

			newDyn := func() *DynamicSetupModel {
				return NewDynamicSetupModel(cfg, mocks.NewMockRepository(), settings, ubuntu, nil)
			}

			// Full wrapped reference at width 80, height 0.
			ref := newDyn()
			refUpdated, _ := ref.Update(tea.WindowSizeMsg{Width: 80, Height: 0})
			expected := plainLines(refUpdated.(*DynamicSetupModel).View().Content)

			// 1) Down traversal
			m := newDyn()
			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*DynamicSetupModel)
			topView := m.View().Content
			assertBounds(topView, 80, 24)

			seenDown := map[string]bool{}
			recordLines(seenDown, topView)
			prev := topView
			for range 600 {
				m = sendKeyDynamic(m, tea.KeyPressMsg{Code: tea.KeyDown})
				view := m.View().Content
				assertBounds(view, 80, 24)
				recordLines(seenDown, view)
				if view == prev {
					break
				}
				prev = view
			}
			for _, line := range expected {
				if strings.TrimSpace(line) == "" {
					continue
				}
				Expect(seenDown).To(HaveKey(normalizeCursorPrefix(line)), "dynamic flow Down missed line: %q", line)
			}

			returnedTop := m.View().Content == topView
			for range 600 {
				if returnedTop {
					break
				}
				m = sendKeyDynamic(m, tea.KeyPressMsg{Code: tea.KeyUp})
				view := m.View().Content
				assertBounds(view, 80, 24)
				if view == topView {
					returnedTop = true
					break
				}
			}
			Expect(returnedTop).To(BeTrue(), "dynamic flow Up did not return to top")

			// 2) PgDn traversal
			m = newDyn()
			updated, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*DynamicSetupModel)
			topView = m.View().Content
			seenPgDn := map[string]bool{}
			recordLines(seenPgDn, topView)
			prev = topView
			for range 200 {
				m = sendKeyDynamic(m, tea.KeyPressMsg{Code: tea.KeyPgDown})
				view := m.View().Content
				assertBounds(view, 80, 24)
				recordLines(seenPgDn, view)
				if view == prev {
					break
				}
				prev = view
			}
			for _, line := range expected {
				if strings.TrimSpace(line) == "" {
					continue
				}
				Expect(seenPgDn).To(HaveKey(line), "dynamic flow PgDn missed line: %q", line)
			}

			// Space on off-screen cursor brings it into view without toggling.
			Expect(m.selected[0]).To(BeFalse())
			m = sendKeyDynamic(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			Expect(m.selected[0]).To(BeFalse())
			_ = m.View().Content
			m = sendKeyDynamic(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			Expect(m.selected[0]).To(BeTrue())
		})
	})

	Describe("wrapping preservation", func() {
		It("counts tabs as the columns they take and leaves no blank line at a break", func() {
			for _, line := range wrapLines("run\t"+strings.Repeat("x", 76)+"\tend", 80) {
				Expect(line).NotTo(ContainSubstring("\t"))
				Expect(lipgloss.Width(line)).To(BeNumerically("<=", 80))
			}
			Expect(wrapLines("      "+strings.Repeat("a", 74)+" b", 80)).To(Equal([]string{"      " + strings.Repeat("a", 74), "      b"}))
		})

		It("ends a view that fits on an empty line, because Bubble Tea can erase an unchanged last line", func() {
			var s scrollState
			Expect(s.fit("step", "title\n\n0/0 plugins\n", "", 80, 24)).To(Equal("title\n\n0/0 plugins\n"))
			Expect(strings.Count(s.fit("step", strings.Repeat("x\n", 24), "", 80, 24), "\n")).To(Equal(23))
		})

		It("preserves every non-space character of the full plan and ANSI styles when wrapped", func() {
			m := newShippedModel()
			m.step = StepConfirmation
			m.refreshInstalledApps()

			rawFull := m.View().Content
			m.width = 80
			m.height = 0
			wrapped80 := m.View().Content
			assertBounds(wrapped80, 80, 10000)

			Expect(stripWhitespace(stripTestANSI(wrapped80))).To(Equal(stripWhitespace(stripTestANSI(rawFull))))

			// Check ANSI style preservation and continuation indent through PluginInstall error wrapping.
			styledModel := newShippedModel()
			styledModel.step = StepPluginInstall
			styledModel.plugins.pluginStatuses = []PluginStatus{{
				Name:   "package-manager-example",
				Status: "error",
				Error:  "\x1b[31mhttps://registry.devex.sh/very/long/unbroken/archive/path/package-manager-example-v1.2.3.tar.gz\x1b[0m",
			}}
			styledRaw := styledModel.View().Content
			styledModel.width = 36
			styledModel.height = 0
			styledWrapped := styledModel.View().Content
			assertBounds(styledWrapped, 36, 10000)
			Expect(stripWhitespace(stripTestANSI(styledWrapped))).To(Equal(stripWhitespace(stripTestANSI(styledRaw))))

			// Wrapping joins the error's own red with the style around it.
			redPattern := regexp.MustCompile(`\x1b\[(?:[0-9:;]*;)?31m`)
			var styledContLines []string
			for _, line := range strings.Split(styledWrapped, "\n") {
				if redPattern.MatchString(line) {
					styledContLines = append(styledContLines, line)
				}
			}
			Expect(len(styledContLines)).To(BeNumerically(">", 1))
			for i, l := range styledContLines {
				Expect(l).To(MatchRegexp(`\x1b\[0?m$`), "the style ends with the line")
				if i > 0 {
					Expect(stripTestANSI(l)).To(HavePrefix("    "))
				}
			}
		})
	})

	Describe("cursor visibility guard for Space and channel switch", func() {
		It("toggles a visible default with Space, but only brings an off-screen cursor into view", func() {
			m := newShippedModel()
			m.step = StepConfirmation
			m.cursor = 0
			m.refreshInstalledApps()

			defaults := m.getDefaultApps()
			Expect(defaults).NotTo(BeEmpty())
			firstDefault := defaults[0].Name

			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*SetupModel)
			_ = m.View().Content

			// Cursor is visible: Space toggles the default.
			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			Expect(m.selections.excludedDefaults[firstDefault]).To(BeTrue())
			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			Expect(m.selections.excludedDefaults[firstDefault]).To(BeFalse())

			// Scroll down so the cursor line is off-screen above the window.
			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnd})
			offscreenView := m.View().Content
			Expect(stripTestANSI(offscreenView)).NotTo(ContainSubstring(">  [x] " + firstDefault))

			// Space must NOT toggle while cursor is off-screen; it brings cursor into view.
			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			Expect(m.selections.excludedDefaults[firstDefault]).To(BeFalse())
			broughtBack := m.View().Content
			Expect(stripTestANSI(broughtBack)).To(ContainSubstring(">  [x] " + firstDefault))

			// Now that cursor is visible again, Space toggles it.
			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			Expect(m.selections.excludedDefaults[firstDefault]).To(BeTrue())
		})

		It("does not switch channel with 'c' while the cursor is off-screen, and brings it into view", func() {
			m := newShippedModel()
			m.step = StepConfirmation
			m.cursor = 0
			m.refreshInstalledApps()

			defaults := m.getDefaultApps()
			targetIdx := -1
			for i, app := range defaults {
				avail := 0
				for _, ch := range app.Channels() {
					if ch.Available {
						avail++
					}
				}
				if avail > 1 {
					targetIdx = i
					break
				}
			}
			Expect(targetIdx).To(BeNumerically(">=", 0))
			m.cursor = targetIdx
			targetName := defaults[targetIdx].Name

			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*SetupModel)
			_ = m.View().Content

			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnd})
			offscreenView := m.View().Content
			Expect(stripTestANSI(offscreenView)).NotTo(ContainSubstring(">  [x] " + targetName))

			beforeChannel := m.selections.selectedChannels[targetName]
			m = sendKeySetup(m, tea.KeyPressMsg{Code: 'c', Text: "c"})
			Expect(m.selections.selectedChannels[targetName]).To(Equal(beforeChannel))
			broughtBack := m.View().Content
			Expect(stripTestANSI(broughtBack)).To(ContainSubstring(">  [x] " + targetName))

			m = sendKeySetup(m, tea.KeyPressMsg{Code: 'c', Text: "c"})
			Expect(m.selections.selectedChannels[targetName]).NotTo(Equal(beforeChannel))
		})
	})

	It("shows an off-screen Git field before Enter edits it", func() {
		m := newShippedModel()
		m.step = StepGitConfig
		m.cursor = 0
		updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 8})
		m = updated.(*SetupModel)
		_ = m.View().Content
		m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnd})
		Expect(stripTestANSI(m.View().Content)).NotTo(ContainSubstring("Full Name"))

		m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnter})
		Expect(m.git.gitInputActive).To(BeFalse())
		Expect(stripTestANSI(m.View().Content)).To(ContainSubstring("> Full Name"))
		m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnter})
		Expect(m.git.gitInputActive).To(BeTrue())
	})

	DescribeTable("follows the highlighted option of a custom step whose text starts with >", func(kind types.QuestionType) {
		opts := make([]types.QuestionOption, 40)
		for i := range opts {
			opts[i] = types.QuestionOption{Label: fmt.Sprintf("Choice %d", i), Value: fmt.Sprint(i)}
		}
		dyn := NewDynamicSetupModel(&types.SetupConfig{
			Metadata: types.SetupMetadata{Name: "quoted", Version: "1.0.0"},
			Steps: []types.SetupStep{{
				ID: "pick", Title: "> Pick", Description: "> quoted description", Type: types.StepTypeQuestion,
				Question: &types.Question{Type: kind, Prompt: "> Choose:", Variable: "choice", Options: opts},
			}, {ID: "done", Title: "All chosen", Type: types.StepTypeInfo}},
		}, mocks.NewMockRepository(), settings, ubuntu, nil)
		updated, _ := dyn.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		dyn = updated.(*DynamicSetupModel)
		_ = dyn.View().Content
		for range 39 {
			dyn = sendKeyDynamic(dyn, tea.KeyPressMsg{Code: tea.KeyDown})
			Expect(dyn.View().Content).NotTo(ContainSubstring(cursorMark))
		}
		Expect(dyn.cursor).To(Equal(39))
		Expect(plainLines(dyn.View().Content)).To(ContainElement(MatchRegexp(`^> .*Choice 39$`)))

		dyn = sendKeyDynamic(dyn, tea.KeyPressMsg{Code: tea.KeyHome})
		Expect(stripTestANSI(dyn.View().Content)).NotTo(ContainSubstring("Choice 39"))
		act := tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		if kind == types.QuestionTypeSelect {
			act = tea.KeyPressMsg{Code: tea.KeyEnter}
		}
		dyn = sendKeyDynamic(dyn, act)
		Expect(dyn.selected[39]).To(BeFalse())
		Expect(stripTestANSI(dyn.View().Content)).To(ContainSubstring("Choice 39"))
	},
		Entry("multiselect", types.QuestionTypeMultiSelect),
		Entry("select, where Enter picks it", types.QuestionTypeSelect),
	)

	It("reports everything the completion screen has no room for after the wizard closes", func() {
		m := newShippedModel()
		Expect(m.CompletionReport()).To(BeEmpty(), "a wizard left early has nothing to report")
		m.step = StepComplete
		for i := range 40 {
			m.installation.addChange(fmt.Sprintf("Change %d", i))
		}
		updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m = updated.(*SetupModel)
		Expect(m.View().Content).NotTo(ContainSubstring("Change 39"))
		Expect(m.CompletionReport()).To(SatisfyAll(
			ContainSubstring("Setup Completed with Issues"), ContainSubstring("Change 0"), ContainSubstring("Change 39")))
	})

	It("scrolls from where the user is instead of jumping back to an off-screen cursor", func() {
		m := newShippedModel()
		m.step = StepConfirmation
		m.cursor = 0
		m.refreshInstalledApps()
		updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m = updated.(*SetupModel)
		_ = m.View().Content
		m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyPgDown})
		page := plainLines(m.View().Content)

		m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyDown})
		Expect(m.cursor).To(BeZero())
		Expect(plainLines(m.View().Content)[0]).To(Equal(page[1]))
		m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyUp})
		Expect(plainLines(m.View().Content)).To(Equal(page))
	})

	Describe("small viewports, step resets, and text input", func() {
		It("scrolls everything instead of pinning the footer when fewer than 3 body rows remain", func() {
			m := newShippedModel()
			m.step = StepConfirmation
			m.refreshInstalledApps()
			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 6})
			m = updated.(*SetupModel)

			top := m.View().Content
			assertBounds(top, 80, 6)
			Expect(top).NotTo(ContainSubstring("Total:"))

			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnd})
			bottom := m.View().Content
			assertBounds(bottom, 80, 6)
			Expect(bottom).To(ContainSubstring("PgUp/PgDn"))
		})

		It("starts at the top when changing steps", func() {
			m := newShippedModel()
			m.step = StepConfirmation
			m.refreshInstalledApps()
			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			m = updated.(*SetupModel)
			topView := m.View().Content

			m = sendKeySetup(m, tea.KeyPressMsg{Code: tea.KeyEnd})
			bottomView := m.View().Content
			Expect(bottomView).NotTo(Equal(topView))

			m = sendKeySetup(m, tea.KeyPressMsg{Code: 'p', Text: "p"})
			gitView := m.View().Content
			Expect(m.step).To(Equal(StepGitConfig))
			Expect(gitView).To(ContainSubstring("Git Configuration"))
		})

		It("brings a default or restored cursor below the fold into view on the first render", func() {
			buildModel := func(defaultIndex int) *DynamicSetupModel {
				opts := make([]types.QuestionOption, 10)
				for i := range opts {
					opts[i] = types.QuestionOption{
						Label:   fmt.Sprintf("Option %d", i+1),
						Value:   fmt.Sprintf("opt-%d", i+1),
						Default: i == defaultIndex,
					}
				}
				return NewDynamicSetupModel(&types.SetupConfig{
					Metadata: types.SetupMetadata{Name: "short", Version: "1.0.0"},
					Steps: []types.SetupStep{
						{
							ID:    "pick",
							Title: "Pick",
							Type:  types.StepTypeQuestion,
							Question: &types.Question{
								Type:     types.QuestionTypeSelect,
								Prompt:   "Choose:",
								Variable: "pick",
								Options:  opts,
							},
						},
						{
							ID:         "end",
							Title:      "End",
							Type:       types.StepTypeInfo,
							Info:       &types.InfoContent{Message: "done"},
							Navigation: types.StepNavigation{AllowBack: true},
						},
					},
				}, mocks.NewMockRepository(), settings, ubuntu, nil)
			}

			// Default option 8 below the fold is visible on the first 7-row render.
			withDefault := buildModel(7)
			updated, _ := withDefault.Update(tea.WindowSizeMsg{Width: 80, Height: 7})
			withDefault = updated.(*DynamicSetupModel)
			firstView := withDefault.View().Content
			assertBounds(firstView, 80, 7)
			Expect(plainLines(firstView)).To(ContainElement(MatchRegexp(`^> Option 8$`)))

			// Restored option 8 after going back is visible on the first 7-row render and Enter selects it immediately.
			restored := buildModel(-1)
			updated, _ = restored.Update(tea.WindowSizeMsg{Width: 80, Height: 7})
			restored = updated.(*DynamicSetupModel)
			_ = restored.View().Content
			for range 7 {
				restored = sendKeyDynamic(restored, tea.KeyPressMsg{Code: tea.KeyDown})
				_ = restored.View().Content
			}
			restored = sendKeyDynamic(restored, tea.KeyPressMsg{Code: tea.KeyEnter})
			Expect(restored.executor.GetCurrentStep().ID).To(Equal("end"))
			_ = restored.View().Content

			restored = sendKeyDynamic(restored, tea.KeyPressMsg{Code: 'b', Text: "b"})
			Expect(restored.executor.GetCurrentStep().ID).To(Equal("pick"))
			backView := restored.View().Content
			assertBounds(backView, 80, 7)
			Expect(plainLines(backView)).To(ContainElement(MatchRegexp(`^> Option 8$`)))

			restored = sendKeyDynamic(restored, tea.KeyPressMsg{Code: tea.KeyEnter})
			Expect(restored.executor.GetCurrentStep().ID).To(Equal("end"))
			Expect(restored.executor.GetState().Answers["pick"]).To(Equal("opt-8"))
		})

		It("still sends normal keys to text inputs while wrapping/scrolling narrow views", func() {
			m := newShippedModel()
			m.step = StepGitConfig
			m.cursor = 0
			m.git.gitFullName = ""
			m.git.gitInputActive = true
			m.git.gitInputField = 0
			updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
			m = updated.(*SetupModel)
			assertBounds(m.View().Content, 60, 12)
			for _, r := range []rune{'j', 'k', ' ', 'c'} {
				m = sendKeySetup(m, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			Expect(m.git.gitFullName).To(Equal("jk c"))

			cfg := &types.SetupConfig{
				Metadata: types.SetupMetadata{Name: "text-flow", Version: "1.0.0"},
				Steps: []types.SetupStep{{
					ID:          "name",
					Title:       "Name",
					Description: strings.Repeat("Long description text explaining the required format. ", 4),
					Type:        types.StepTypeQuestion,
					Question: &types.Question{
						Type:     types.QuestionTypeText,
						Prompt:   "Your name:",
						Variable: "name",
					},
				}},
			}
			dyn := NewDynamicSetupModel(cfg, mocks.NewMockRepository(), settings, ubuntu, nil)
			dynUpdated, _ := dyn.Update(tea.WindowSizeMsg{Width: 60, Height: 10})
			dyn = dynUpdated.(*DynamicSetupModel)
			assertBounds(dyn.View().Content, 60, 10)
			for _, r := range []rune{'j', 'k', ' ', 'q'} {
				dyn = sendKeyDynamic(dyn, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			Expect(dyn.textInput.Value()).To(Equal("jk q"))
		})
	})

	Describe("automated plan output", func() {
		It("prints the complete unwindowed plan with totals and without interactive key help", func() {
			m := newShippedModel()
			m.width = 80
			m.height = 24
			m.refreshInstalledApps()

			out := sdktest.CaptureStdout(GinkgoT(), func() {
				printAutomatedSetupPlan(m)
			})

			Expect(out).To(ContainSubstring("Total:"))
			Expect(out).To(ContainSubstring("Setup will make these changes:"))
			for _, app := range m.buildAppList() {
				Expect(out).To(ContainSubstring(app.Name))
			}
			Expect(out).NotTo(ContainSubstring("Use ↑/↓"))
			Expect(out).NotTo(ContainSubstring("PgUp/PgDn"))
			Expect(out).NotTo(ContainSubstring("Space to skip"))
			Expect(out).NotTo(ContainSubstring("Enter to start installation"))
			Expect(strings.Count(out, "\n")).To(BeNumerically(">", 24))
		})
	})
})
