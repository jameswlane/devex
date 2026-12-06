//go:build !windows

package setup

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

// Setup specs must not run real package managers unless they opt in.
var _ = BeforeEach(func() {
	original := preparePackageBatch
	preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
		return tui.PackageBatch{}, nil
	}
	DeferCleanup(func() { preparePackageBatch = original })
	originalSources := prepareAptSources
	prepareAptSources = func(context.Context, types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) error {
		return nil
	}
	DeferCleanup(func() { prepareAptSources = originalSources })
})

var _ = Describe("Automated setup package batching", func() {
	aptApp := func(name, packages string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Description: name + " test app", Category: "Development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": strings.Fields(packages),
					"options":  map[string]any{"uninstall_command": packages},
				},
			}},
		}
	}

	It("runs one apt-get update and one batched install, then each app's own lifecycle", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "dpkg-query")
		recorder.Fallback("dpkg-query", sdktest.Response{Stdout: "gh\tinstall ok installed\n"})
		viper.Set("apt-lists-max-age", "0s")
		DeferCleanup(func() { viper.Set("apt-lists-max-age", nil) })
		preparePackageBatch = tui.PreparePackageBatch
		// Test mode reports the apt installer plugin as available.
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		batched := map[string]bool{}
		installAutomatedApp = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			batched[app.Name] = installers.PackagesInstalled(ctx, app.Name)
			return nil
		}

		apps := []types.CrossPlatformApp{aptApp("bat", "bat"), aptApp("fzf", "fzf"), aptApp("GitHub CLI", "gh"), aptApp("jq", "jq"), aptApp("databases", "sqlite3 libsqlite3-0")}
		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), apps, map[string]bool{"jq": true}, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())

		var updates, installs []sdktest.Call
		for _, call := range recorder.Calls("apt-get") {
			switch call.Args[0] {
			case "update":
				updates = append(updates, call)
			case "install":
				installs = append(installs, call)
			}
		}
		Expect(updates).To(HaveLen(1))
		Expect(installs).To(HaveLen(1))
		Expect(installs[0].Args).To(Equal([]string{"install", "-y", "bat", "fzf", "sqlite3", "libsqlite3-0"}))
		Expect(batched).To(Equal(map[string]bool{"bat": true, "fzf": true, "databases": true}))
		results := map[string]tui.AppOutcome{}
		for _, result := range outcomes.Results() {
			results[result.Name] = result.Outcome
		}
		Expect(results).To(Equal(map[string]tui.AppOutcome{"bat": tui.OutcomeInstalled, "fzf": tui.OutcomeInstalled, "GitHub CLI": tui.OutcomeSkipped, "jq": tui.OutcomeSkipped, "databases": tui.OutcomeInstalled}))
	})

	It("fails an app whose APT sources could not be prepared instead of installing it without them", func() {
		// The fake sudo keeps authorization checks off the host.
		sdktest.NewRecorder(GinkgoT(), "apt-get")
		sourceErr := errors.New("prepare APT sources for GitHub CLI: failed to add GPG key")
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{SourceErrors: map[string]error{"GitHub CLI": sourceErr}}, sourceErr
		}
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		var ran []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			return nil
		}

		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{aptApp("GitHub CLI", "gh"), aptApp("bat", "bat")}, nil, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())

		Expect(err).NotTo(HaveOccurred())
		Expect(ran).To(Equal([]string{"bat"}))
		Expect(failures).To(Equal([]string{"failed to install GitHub CLI: " + sourceErr.Error()}))
		results := map[string]tui.AppOutcome{}
		for _, result := range outcomes.Results() {
			results[result.Name] = result.Outcome
		}
		Expect(results).To(Equal(map[string]tui.AppOutcome{"GitHub CLI": tui.OutcomeFailed, "bat": tui.OutcomeInstalled}))
	})
	It("writes the APT sources of an app the batch left out before it installs", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "dpkg-query", "bash")
		viper.Set("apt-lists-max-age", "0s")
		DeferCleanup(func() { viper.Set("apt-lists-max-age", nil) })
		preparePackageBatch = tui.PreparePackageBatch
		prepareAptSources = tui.PrepareAptSources
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		dir := GinkgoT().TempDir()
		source := filepath.Join(dir, "github-cli.list")
		// Options keep the app out of the batch, so the batch never writes its sources.
		gh := types.CrossPlatformApp{
			Name: "GitHub CLI", Description: "GitHub CLI test app", Category: "Development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"gh"},
					"options": map[string]any{
						"flags":       []string{"--no-install-recommends"},
						"apt_sources": []types.AptSource{{SourceName: source, SourceRepo: "deb https://cli.github.com/packages stable main"}},
					},
				},
			}},
		}
		var written bool
		installAutomatedApp = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			for _, call := range recorder.Calls("bash") {
				if strings.Contains(call.Args[1], "tee "+source) {
					written = true
				}
			}
			return nil
		}

		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{gh}, nil, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())

		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())
		Expect(written).To(BeTrue())
	})
})
