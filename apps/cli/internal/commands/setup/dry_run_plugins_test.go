//go:build !windows

package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func snapshotDirTree(root string) map[string]string {
	GinkgoHelper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			tree[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		tree[rel] = "file:" + hex.EncodeToString(sum[:])
		return nil
	})
	Expect(err).NotTo(HaveOccurred())
	return tree
}

var _ = Describe("Automated dry-run installed plugin checks (#1324)", func() {
	var (
		home      string
		probeLog  string
		pluginDir string
		teamDir   string
		ubuntu    platform.DetectionResult
	)

	installFakeAptPlugin := func(installedIDs ...string) {
		GinkgoHelper()
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
		info, err := json.Marshal(sdk.PluginInfo{
			APIVersion: sdk.APIVersion,
			Name:       "package-manager-apt",
			Version:    "1.0.0",
			Provides:   []string{"apt"},
			Schemas:    []string{"item"},
			Commands: []sdk.PluginCommand{
				{Name: sdk.CommandInstall},
				{Name: sdk.CommandIsInstalled},
			},
			SupportsDescribe: true,
		})
		Expect(err).NotTo(HaveOccurred())

		var matchCases strings.Builder
		for _, id := range installedIDs {
			fmt.Fprintf(&matchCases, "    %q) status=installed ;;\n", id)
		}
		// Write probe log outside $HOME so the home-tree check sees only CLI writes.
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = --plugin-info ]; then
  printf '%%s\n' '%s'
  exit 0
fi
request=$(while IFS= read -r line || [ -n "$line" ]; do printf '%%s' "$line"; done < "$2")
printf '%%s\n' "$request" >> '%s'
case "$request" in
*'"command":"schema"'*)
  printf '{"type":"result","item":"schema","status":"installed","data":{"properties":{"item":{"type":"object"}}}}\n' > "$4" ;;
*'"command":"describe"'*'"id":"refused"'*|*'"id":"refused"'*'"command":"describe"'*)
  printf '{"type":"result","item":"refused","status":"failed","error":"key URL must use HTTPS"}\n' > "$4"
  exit 1 ;;
*'"command":"describe"'*) exit 3 ;;
*)
  for id in git ripgrep "GitHub CLI"; do
    status=not_installed
    case "$id" in
%s    esac
    case "$request" in
      *"\"id\":\"$id\""*) printf '{"type":"result","item":"%%s","status":"%%s"}\n' "$id" "$status" >> "$4" ;;
    esac
  done ;;
esac
`, info, probeLog, matchCases.String())
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-package-manager-apt"), []byte(script), 0o700)).To(Succeed()) //nolint:gosec // test plugin fixture
	}

	writePolicy := func(contents string) {
		GinkgoHelper()
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		if runtime.GOOS != "linux" {
			Skip("automated setup plans for the detected host; these entries are for Linux")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set("dry-run", true)

		home = GinkgoT().TempDir()
		probeLog = filepath.Join(GinkgoT().TempDir(), "plugin-calls.log")
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")

		// Isolate PATH so host binaries never count as installed.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())

		teamDir = filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		previousSystemPolicy := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
		DeferCleanup(func() { security.SystemOrgPolicyPath = previousSystemPolicy })

		pluginDir = sdk.PathsForHome(home).Plugins()

		ubuntu = platform.DetectionResult{
			OS:           "linux",
			Distribution: "ubuntu",
			Version:      "24.04",
			Architecture: "amd64",
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))

		// Use the real sdk.NewCommandContext restricted to the plugin fixture.
		origCmd := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = origCmd })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if filepath.Dir(name) == pluginDir {
				return exec.CommandContext(ctx, name, args...) //nolint:gosec // test plugin fixture
			}
			return exec.CommandContext(ctx, "false")
		}
	})

	aptApp := func(name, pkg string, isDefault bool) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:    name,
			Default: isDefault,
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{pkg}},
			}},
		}
	}

	Describe("RunAutomatedSetup", func() {
		It("marks installed apps as skipped, excludes them from totals, and leaves home unchanged", func() {
			installFakeAptPlugin("git")
			settings := config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{
					aptApp("git", "git", true),
					aptApp("ripgrep", "ripgrep", true),
				},
			}

			before := snapshotDirTree(home)
			var runErr error
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
			after := snapshotDirTree(home)

			Expect(runErr).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("git"))
			Expect(out).To(ContainSubstring("already installed, will skip"))
			Expect(out).To(ContainSubstring("Total: 1 apps to install, 1 already installed"))
			Expect(probeLog).To(BeAnExistingFile())
			calls, err := os.ReadFile(probeLog)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(calls)).To(ContainSubstring(`"command":"is-installed"`))
			Expect(after).To(Equal(before))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())
		})

		It("warns about a slow setup preview without refusing the app (#1791)", func() {
			installFakeAptPlugin()
			original := installpreview.WithTimeout
			DeferCleanup(func() { installpreview.WithTimeout = original })
			installpreview.WithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 0)
			}
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				Expect(previewRefusals(context.Background(), []types.CrossPlatformApp{aptApp("git", "git", true)}, nil, map[string]pluginPreview{})).To(BeEmpty())
			})
			Expect(out).To(ContainSubstring("git: the plugin did not answer within 30s. Try again"))
		})

		It("gives the plugin's reason for refusing an app, and fails (#1694)", func() {
			installFakeAptPlugin()
			dependent := aptApp("dependent", "dependent", true)
			dependent.DependsOn = []string{"refused"}
			settings := config.CrossPlatformSettings{
				HomeDir:              home,
				ApplicationOverrides: []types.CrossPlatformApp{aptApp("git", "git", true), aptApp("refused", "refused", true), dependent},
			}
			before := snapshotDirTree(home)
			var runErr error
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
			Expect(runErr).To(MatchError("these applications would fail: refused, dependent"))
			Expect(out).To(And(
				MatchRegexp("refused.* — cannot install"),
				ContainSubstring("Total: 1 apps to install"),
				ContainSubstring("refused would fail: key URL must use HTTPS\n"),
				ContainSubstring("dependent would fail: dependency refused cannot be installed\n"),
			))
			Expect(snapshotDirTree(home)).To(Equal(before))
		})

		It("refuses an app for another terminal that needs a refused one (#1694)", func() {
			installFakeAptPlugin()
			originalPlan, originalSplit := planTerminalInstalls, splitsByTerminal
			DeferCleanup(func() { planTerminalInstalls, splitsByTerminal = originalPlan, originalSplit })
			splitsByTerminal = true
			refused, dependent := aptApp("refused", "refused", true), aptApp("dependent", "dependent", true)
			dependent.DependsOn = []string{"refused"}
			planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
				return tui.TerminalPlan{Ready: []types.CrossPlatformApp{refused}, Other: []string{"dependent"}}
			}
			settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{refused, dependent}}
			var runErr error
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
			Expect(runErr).To(MatchError("these applications would fail: refused, dependent"))
			Expect(out).To(ContainSubstring("dependent would fail: dependency refused cannot be installed\n"))
			Expect(out).NotTo(ContainSubstring("devex install"))
		})

		It("names a plugin that did not answer in the plan and lists its apps as not installed (#1329)", func() {
			installFakeAptPlugin("git")
			installers.ResetUnansweredPluginsForTesting()
			DeferCleanup(installers.ResetUnansweredPluginsForTesting)
			originalLimit := installers.InstalledCheckTimeout
			DeferCleanup(func() { installers.InstalledCheckTimeout = originalLimit })
			installers.InstalledCheckTimeout = func(int) time.Duration { return time.Millisecond }
			Expect(installers.RunInstalledCheck(context.Background(), "package-manager-apt", 1, func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			})).To(MatchError(installers.ErrInstalledCheckTimeout))

			settings := config.CrossPlatformSettings{
				HomeDir:              home,
				ApplicationOverrides: []types.CrossPlatformApp{aptApp("git", "git", true)},
			}
			var runErr error
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
			Expect(runErr).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("Plugin package-manager-apt did not answer the installed check"))
			Expect(out).To(ContainSubstring("Total: 1 apps to install"))
		})

		It("allows a denied app that is already installed and still denies a missing one", func() {
			installFakeAptPlugin("git")
			settings := config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{
					aptApp("git", "git", true),
					aptApp("ripgrep", "ripgrep", true),
				},
			}

			writePolicy("version: '1'\napplications:\n  deny: [git]\n")
			before := snapshotDirTree(home)
			var runErr error
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
			Expect(runErr).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("Total: 1 apps to install, 1 already installed"))
			Expect(snapshotDirTree(home)).To(Equal(before))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())

			writePolicy("version: '1'\napplications:\n  deny: [ripgrep]\n")
			beforeDenied := snapshotDirTree(home)
			sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
			Expect(runErr).To(MatchError(And(
				ContainSubstring("organization policy denied installation:"),
				ContainSubstring(`"ripgrep"`),
			)))
			Expect(snapshotDirTree(home)).To(Equal(beforeDenied))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())
		})
	})

	Describe("RunAutomatedApplicationList", func() {
		It("allows a denied vcs-host prerequisite when installed and fails when missing, without writing home", func() {
			viper.Set("stack", map[string]any{"vcs-host": "github"})
			ghApp := aptApp("GitHub CLI", "gh", false)
			settings := config.CrossPlatformSettings{
				HomeDir:              home,
				ApplicationOverrides: []types.CrossPlatformApp{ghApp},
			}
			writePolicy("version: '1'\napplications:\n  deny: ['GitHub CLI']\n")

			installFakeAptPlugin("GitHub CLI")
			before := snapshotDirTree(home)
			var runErr error
			sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedApplicationList(context.Background(), mocks.NewMockRepository(), settings, nil, installNothing)
			})
			Expect(runErr).NotTo(HaveOccurred())
			Expect(probeLog).To(BeAnExistingFile())
			Expect(snapshotDirTree(home)).To(Equal(before))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())

			// Now report GitHub CLI as missing: policy must deny it.
			installFakeAptPlugin()
			beforeMissing := snapshotDirTree(home)
			sdktest.CaptureStdout(GinkgoT(), func() {
				runErr = RunAutomatedApplicationList(context.Background(), mocks.NewMockRepository(), settings, nil, installNothing)
			})
			Expect(runErr).To(MatchError(And(
				ContainSubstring("organization policy denied installation:"),
				ContainSubstring(`"GitHub CLI"`),
			)))
			Expect(snapshotDirTree(home)).To(Equal(beforeMissing))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())
		})
	})

	Describe("PendingGitHostApps", func() {
		It("excludes installed vcs-host prerequisites and keeps missing ones without writing home", func() {
			viper.Set("stack", map[string]any{"vcs-host": "github"})
			ghApp := aptApp("GitHub CLI", "gh", false)
			settings := config.CrossPlatformSettings{
				HomeDir:              home,
				ApplicationOverrides: []types.CrossPlatformApp{ghApp},
			}
			writePolicy("version: '1'\napplications:\n  deny: ['GitHub CLI']\n")

			installFakeAptPlugin("GitHub CLI")
			before := snapshotDirTree(home)
			pending, err := PendingGitHostApps(context.Background(), mocks.NewMockRepository(), settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(pending).To(BeEmpty())
			Expect(probeLog).To(BeAnExistingFile())
			Expect(snapshotDirTree(home)).To(Equal(before))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())
			_, err = agentapi.CheckOrgPolicy(context.Background(), agentapi.SelectionResult{Apps: pending, Settings: settings})
			Expect(err).NotTo(HaveOccurred())

			installFakeAptPlugin()
			beforeMissing := snapshotDirTree(home)
			pending, err = PendingGitHostApps(context.Background(), mocks.NewMockRepository(), settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(pending).To(HaveLen(1))
			Expect(pending[0].Name).To(Equal("GitHub CLI"))
			Expect(snapshotDirTree(home)).To(Equal(beforeMissing))
			Expect(installers.IsInstallerSupported(context.Background(), "apt")).To(BeFalse())
			_, err = agentapi.CheckOrgPolicy(context.Background(), agentapi.SelectionResult{Apps: pending, Settings: settings})
			Expect(err).To(MatchError(And(
				ContainSubstring("organization policy denied installation:"),
				ContainSubstring(`"GitHub CLI"`),
			)))
		})
	})
})
