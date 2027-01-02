package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

type fakeBrewCall struct {
	Args         []string
	NonInteract  string
	NoAnalytics  string
	NoAutoUpdate string
	CaskOpts     string
}

type fakeBrewHarness struct {
	binDir    string
	stateDir  string
	dataHome  string
	logFile   string
	tapsFile  string
	pkgsFile  string
	casksFile string
}

func newFakeBrewHarness() *fakeBrewHarness {
	testhost.SkipOnWindows(GinkgoT(), "the fake brew is a shell script")
	if sdk.NewPrivilegeResolver().Elevated {
		// The SDK refuses user-scope brew runs from an elevated process that
		// cannot drop to a user, before the fake brew would ever run.
		Skip("the fake brew harness requires a non-elevated process for user-scope operations")
	}
	root := GinkgoT().TempDir()
	binDir := filepath.Join(root, "bin")
	stateDir := filepath.Join(root, "state")
	dataHome := filepath.Join(root, "xdg-data")
	homeDir := filepath.Join(root, "home")
	Expect(os.MkdirAll(binDir, 0o755)).To(Succeed())
	Expect(os.MkdirAll(stateDir, 0o755)).To(Succeed())
	Expect(os.MkdirAll(dataHome, 0o755)).To(Succeed())
	Expect(os.MkdirAll(homeDir, 0o755)).To(Succeed())

	h := &fakeBrewHarness{
		binDir:    binDir,
		stateDir:  stateDir,
		dataHome:  dataHome,
		logFile:   filepath.Join(stateDir, "calls.log"),
		tapsFile:  filepath.Join(stateDir, "taps.txt"),
		pkgsFile:  filepath.Join(stateDir, "formulae.txt"),
		casksFile: filepath.Join(stateDir, "casks.txt"),
	}
	Expect(os.WriteFile(h.logFile, nil, 0o600)).To(Succeed())
	Expect(os.WriteFile(h.tapsFile, nil, 0o600)).To(Succeed())
	Expect(os.WriteFile(h.pkgsFile, nil, 0o600)).To(Succeed())
	Expect(os.WriteFile(h.casksFile, nil, 0o600)).To(Succeed())

	script := fmt.Sprintf(`#!/bin/sh
set -eu
LOG=%q
TAPS=%q
FORMULAE=%q
CASKS=%q

printf '%%s\t%%s\t%%s\t%%s\t' "${NONINTERACTIVE:-}" "${HOMEBREW_NO_ANALYTICS:-}" "${HOMEBREW_NO_AUTO_UPDATE:-}" "${HOMEBREW_CASK_OPTS:-}" >> "$LOG"
first=1
for arg in "$@"; do
  if [ "$first" -eq 0 ]; then
    printf '\037' >> "$LOG"
  fi
  printf '%%s' "$arg" >> "$LOG"
  first=0
done
printf '\n' >> "$LOG"

cmd="${1:-}"
shift || true

case "$cmd" in
  tap)
    if [ "$#" -eq 0 ]; then
      cat "$TAPS"
      exit 0
    fi
    tap_name=$(printf '%%s' "$1" | tr '[:upper:]' '[:lower:]')
    if [ -f "$TAPS.fail" ]; then exit 1; fi
    if [ -f "$TAPS.hang" ]; then
      : > "$TAPS.started"
      while [ -d "$(dirname "$TAPS")" ]; do sleep 0.05; done
      exit 1
    fi
    if ! grep -Fxq "$tap_name" "$TAPS"; then
      printf '%%s\n' "$tap_name" >> "$TAPS"
    fi
    if [ -f "$TAPS.fail-after-add" ]; then exit 1; fi
    exit 0
    ;;
  tap-info)
    [ "$1" = "--json" ] || exit 1
    if [ -f "$TAPS.info" ]; then
      cat "$TAPS.info"
    else
      printf '[{"remote":"https://github.com/%%s/homebrew-%%s"}]\n' "${2%%/*}" "${2##*/}"
    fi
    exit 0
    ;;
  untap)
    tap_name=$(printf '%%s' "$1" | tr '[:upper:]' '[:lower:]')
    grep -Fxv "$tap_name" "$TAPS" > "${TAPS}.tmp" || true
    mv "${TAPS}.tmp" "$TAPS"
    exit 0
    ;;
  install)
    # Specs that race install against uninstall create install-gate; the
    # install then signals install-started and waits for install-release.
    STATE=$(dirname "$TAPS")
    if [ -f "$STATE/install-gate" ]; then
      : > "$STATE/install-started"
      while [ ! -f "$STATE/install-release" ] && [ -d "$STATE" ]; do sleep 0.05; done
    fi
    kind="formula"
    for arg in "$@"; do
      case "$arg" in
        --cask) kind="cask" ;;
        --formula) kind="formula" ;;
        *)
          target="$FORMULAE"
          if [ "$kind" = "cask" ]; then target="$CASKS"; fi
          if ! grep -Fxq "$arg" "$target"; then
            printf '%%s\n' "$arg" >> "$target"
          fi
          ;;
      esac
    done
    exit 0
    ;;
  uninstall)
    kind=""
    for arg in "$@"; do
      case "$arg" in
        --cask) kind="cask" ;;
        --formula) kind="formula" ;;
        *)
          found=0
          if [ "$kind" != "cask" ] && grep -Fxq "$arg" "$FORMULAE"; then
            found=1
            grep -Fxv "$arg" "$FORMULAE" > "${FORMULAE}.tmp" || true
            mv "${FORMULAE}.tmp" "$FORMULAE"
          fi
          if [ "$kind" != "formula" ] && grep -Fxq "$arg" "$CASKS"; then
            found=1
            grep -Fxv "$arg" "$CASKS" > "${CASKS}.tmp" || true
            mv "${CASKS}.tmp" "$CASKS"
          fi
          if [ "$found" -eq 0 ]; then
            printf 'Error: No such keg or cask: %%s\n' "$arg" >&2
            exit 1
          fi
          ;;
      esac
    done
    exit 0
    ;;
  list)
    if [ "${1:-}" = "--full-name" ]; then
      cat "$FORMULAE" "$CASKS"
      exit 0
    fi
    if [ "${1:-}" = "--versions" ]; then
      kind="${2:-}"
      pkg="${3:-}"
      if [ "$kind" = "--cask" ]; then
        case "$pkg" in
          */*) exit 1 ;;
        esac
        while IFS= read -r line || [ -n "$line" ]; do
          [ -n "$line" ] || continue
          token="${line##*/}"
          if [ "$token" = "$pkg" ]; then
            printf '%%s 1.0.0\n' "$pkg"
            exit 0
          fi
        done < "$CASKS"
        exit 1
      fi
      if grep -Fxq "$pkg" "$FORMULAE"; then
        printf '%%s 1.0.0\n' "$pkg"
        exit 0
      fi
      exit 1
    fi
    cat "$FORMULAE" "$CASKS"
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`, h.logFile, h.tapsFile, h.pkgsFile, h.casksFile)

	brewPath := filepath.Join(binDir, "brew")
	Expect(os.WriteFile(brewPath, []byte(script), 0o755)).To(Succeed())

	GinkgoT().Setenv("PATH", binDir+":/usr/bin:/bin")
	testhost.SetHome(GinkgoT(), homeDir)
	GinkgoT().Setenv("XDG_DATA_HOME", dataHome)
	// An inherited DEVEX_DATA_DIR wins over XDG_DATA_HOME; keep ownership
	// writes inside the spec's directory.
	GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(dataHome, "devex"))
	GinkgoT().Setenv("NONINTERACTIVE", "")
	GinkgoT().Setenv("HOMEBREW_NO_ANALYTICS", "")
	GinkgoT().Setenv("HOMEBREW_NO_AUTO_UPDATE", "")
	GinkgoT().Setenv("HOMEBREW_CASK_OPTS", "")

	return h
}

func (h *fakeBrewHarness) seedTaps(taps ...string) {
	lines := make([]string, 0, len(taps))
	for _, t := range taps {
		lines = append(lines, strings.ToLower(t))
	}
	Expect(os.WriteFile(h.tapsFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600)).To(Succeed())
}

func (h *fakeBrewHarness) seedFormulae(pkgs ...string) {
	Expect(os.WriteFile(h.pkgsFile, []byte(strings.Join(pkgs, "\n")+"\n"), 0o600)).To(Succeed())
}

func (h *fakeBrewHarness) seedCasks(casks ...string) {
	Expect(os.WriteFile(h.casksFile, []byte(strings.Join(casks, "\n")+"\n"), 0o600)).To(Succeed())
}

func (h *fakeBrewHarness) calls() []fakeBrewCall {
	data, err := os.ReadFile(h.logFile)
	Expect(err).NotTo(HaveOccurred())
	raw := strings.TrimRight(string(data), "\r\n")
	if raw == "" {
		return nil
	}
	var out []fakeBrewCall
	for _, line := range strings.Split(raw, "\n") {
		parts := strings.SplitN(line, "\t", 5)
		Expect(parts).To(HaveLen(5))
		var args []string
		if parts[4] != "" {
			args = strings.Split(parts[4], "\x1f")
		}
		out = append(out, fakeBrewCall{
			NonInteract:  parts[0],
			NoAnalytics:  parts[1],
			NoAutoUpdate: parts[2],
			CaskOpts:     parts[3],
			Args:         args,
		})
	}
	return out
}

func (h *fakeBrewHarness) resetLog() {
	Expect(os.WriteFile(h.logFile, nil, 0o600)).To(Succeed())
}

func (h *fakeBrewHarness) ownershipPath() string {
	return filepath.Join(h.dataHome, "devex", "package-manager-brew", "ownership.json")
}

func (h *fakeBrewHarness) readOwnedTaps() []string {
	data, err := os.ReadFile(h.ownershipPath())
	if os.IsNotExist(err) {
		return nil
	}
	Expect(err).NotTo(HaveOccurred())
	var state struct {
		Version int                       `json:"version"`
		Taps    map[string]map[string]any `json:"taps"`
	}
	Expect(json.Unmarshal(data, &state)).To(Succeed())
	out := make([]string, 0, len(state.Taps))
	for name := range state.Taps {
		out = append(out, name)
	}
	return out
}

var _ = Describe("Brew taps, ownership, and plugin-wide settings", func() {
	var (
		harness *fakeBrewHarness
		plugin  *BrewPlugin
	)

	BeforeEach(func() {
		harness = newFakeBrewHarness()
		plugin = NewBrewPlugin()
	})

	Describe("tap ownership intent and remote", func() {
		item := map[string]any{
			"id": "tool", "packages": []string{"acme/tools/tool"},
			"tap": map[string]any{"name": "acme/tools", "url": "https://example.com/tools"},
		}
		run := func(command string) (sdk.Response, error) {
			GinkgoHelper()
			return sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).Build())
		}
		setInfo := func(info string) {
			GinkgoHelper()
			Expect(os.WriteFile(harness.tapsFile+".info", []byte(info), 0o600)).To(Succeed())
		}

		It("does not tap when the intent cannot be saved", func() {
			// Loading follows the symlink but publishing over it is refused.
			Expect(os.MkdirAll(filepath.Dir(harness.ownershipPath()), 0o700)).To(Succeed())
			testhost.Symlink(GinkgoT(), os.DevNull, harness.ownershipPath())
			_, err := run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring("refusing non-regular ownership state file")))
			Expect(os.ReadFile(harness.tapsFile)).To(BeEmpty())
			Expect(harness.calls()).To(HaveLen(1))
		})

		It("rechecks a failed tap and drops the intent when the tap is absent", func() {
			Expect(os.WriteFile(harness.tapsFile+".fail", nil, 0o600)).To(Succeed())
			_, err := run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring("add Homebrew tap acme/tools")))
			Expect(harness.calls()).To(HaveLen(3))
			Expect(harness.calls()[2].Args).To(Equal([]string{"tap"}))
			Expect(harness.ownershipPath()).To(BeAnExistingFile())
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		})

		It("rechecks a cancelled tap and drops the intent when the tap is absent", func() {
			Expect(os.WriteFile(harness.tapsFile+".hang", nil, 0o600)).To(Succeed())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer GinkgoRecover()
				_, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Build())
				done <- err
			}()
			Eventually(harness.tapsFile+".started", "10s", "20ms").Should(BeAnExistingFile())
			cancel()
			var err error
			Eventually(done, "10s").Should(Receive(&err))
			Expect(err).To(MatchError(ContainSubstring("add Homebrew tap acme/tools")))
			Expect(harness.calls()).To(HaveLen(3))
			Expect(harness.calls()[2].Args).To(Equal([]string{"tap"}))
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		})

		It("keeps the intent if brew reports failure after adding the tap", func() {
			Expect(os.WriteFile(harness.tapsFile+".fail-after-add", nil, 0o600)).To(Succeed())
			_, err := run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring("add Homebrew tap acme/tools")))
			Expect(harness.readOwnedTaps()).To(ConsistOf("acme/tools"))

			setInfo(`[{"remote":"https://example.com/tools.git"}]`)
			_, err = run(sdk.CommandUninstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(harness.tapsFile)).To(BeEmpty())
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		})

		DescribeTable("checks the default remote after an interrupted install", func(remote string, removed bool) {
			defaultItem := map[string]any{"id": "tool", "packages": []string{"tool"}, "tap": map[string]any{"name": "acme/tools"}}
			setInfo("invalid")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(defaultItem).Build())
			Expect(err).To(MatchError(ContainSubstring("decode Homebrew tap acme/tools info")))
			Expect(harness.readOwnedTaps()).To(ConsistOf("acme/tools"))

			setInfo(fmt.Sprintf(`[{"remote":%q}]`, remote))
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(defaultItem).Build())
			Expect(err).NotTo(HaveOccurred())
			if removed {
				Expect(os.ReadFile(harness.tapsFile)).To(BeEmpty())
			} else {
				Expect(os.ReadFile(harness.tapsFile)).To(ContainSubstring("acme/tools"))
			}
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		},
			Entry("untaps the expected GitHub repository", "https://github.com/acme/homebrew-tools.git", true),
			Entry("untaps the expected GitHub repository in another letter case", "https://GitHub.com/Acme/homebrew-Tools", true),
			Entry("preserves another repository", "https://github.com/other/homebrew-tools", false),
		)

		It("keeps a user replacement and forgets ownership when its remote changed", func() {
			setInfo(`[{"remote":"https://mirror.example/tools.git"}]`)
			_, err := run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			setInfo(`[{"remote":"https://example.com/tools"}]`)
			resp, err := run(sdk.CommandUninstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(harness.tapsFile)).To(ContainSubstring("acme/tools"))
			Expect(harness.readOwnedTaps()).To(BeEmpty())
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind: "repository", Action: "skipped", Name: "acme/tools",
				Detail: map[string]any{"url": "https://example.com/tools", "reason": "tap remote changed; not DevEx's tap"},
			}))
		})

		It("untaps an equivalent live remote even when different from the requested URL", func() {
			setInfo(`[{"remote":"https://MIRROR.example/tools.git/"}]`)
			_, err := run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			setInfo(`[{"remote":"https://mirror.example/tools"}]`)
			_, err = run(sdk.CommandUninstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(harness.tapsFile)).To(BeEmpty())
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		})

		It("leaves the tap and record intact if the live remote cannot be verified", func() {
			_, err := run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			setInfo(`[{}]`)
			_, err = run(sdk.CommandUninstall)
			Expect(err).To(HaveOccurred())
			Expect(harness.readOwnedTaps()).To(ConsistOf("acme/tools"))
			Expect(os.ReadFile(harness.tapsFile)).NotTo(BeEmpty())
		})
	})

	Describe("tap lifecycle and deduplication", func() {
		It("taps each unique missing tap once per call across settings and items, with NONINTERACTIVE=1", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Settings(map[string]any{
					"taps": []map[string]any{
						{"name": "corp/tools", "url": "https://git.corp.example/homebrew-tools.git"},
						{"name": "anomalyco/tap"},
					},
				}).
				Items(
					map[string]any{
						"id":       "opencode",
						"packages": []string{"anomalyco/tap/opencode"},
						"tap":      map[string]any{"name": "anomalyco/tap"},
					},
					map[string]any{
						"id":       "opencode-helper",
						"packages": []string{"anomalyco/tap/helper"},
						"tap":      map[string]any{"name": "AnomalyCo/tap"},
					},
					map[string]any{
						"id":       "orca",
						"packages": []string{"stablyai/orca/orca"},
						"cask":     true,
						"tap":      map[string]any{"name": "stablyai/orca"},
					},
				).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())

			calls := harness.calls()
			var tapListCalls, tapAddCalls [][]string
			for _, c := range calls {
				if len(c.Args) == 1 && c.Args[0] == "tap" {
					tapListCalls = append(tapListCalls, c.Args)
				}
				if len(c.Args) >= 2 && c.Args[0] == "tap" {
					Expect(c.NonInteract).To(Equal("1"))
					tapAddCalls = append(tapAddCalls, c.Args)
				}
			}
			Expect(tapListCalls).To(HaveLen(1))
			Expect(tapAddCalls).To(Equal([][]string{
				{"tap", "corp/tools", "https://git.corp.example/homebrew-tools.git"},
				{"tap", "anomalyco/tap"},
				{"tap", "stablyai/orca"},
			}))
			Expect(harness.readOwnedTaps()).To(ConsistOf("corp/tools", "anomalyco/tap", "stablyai/orca"))
		})

		It("never records or untaps a pre-existing user tap", func() {
			harness.seedTaps("anomalyco/tap")

			installReq := sdktest.NewRequest(sdk.CommandInstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, installReq)
			Expect(err).NotTo(HaveOccurred())

			for _, c := range harness.calls() {
				if len(c.Args) >= 2 && c.Args[0] == "tap" {
					Fail(fmt.Sprintf("unexpected brew tap add call: %v", c.Args))
				}
			}
			Expect(harness.readOwnedTaps()).To(BeEmpty())

			harness.resetLog()
			uninstallReq := sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build()
			_, err = sdktest.RunProvider(context.Background(), plugin, uninstallReq)
			Expect(err).NotTo(HaveOccurred())

			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("untap"))
			}
		})

		It("untaps a DevEx-owned tap on uninstall only when unused and not in settings.taps, without --force", func() {
			installReq := sdktest.NewRequest(sdk.CommandInstall).
				Items(
					map[string]any{
						"id":       "kilo",
						"packages": []string{"Kilo-Org/tap/kilo"},
						"tap":      map[string]any{"name": "Kilo-Org/tap"},
					},
					map[string]any{
						"id":       "opencode",
						"packages": []string{"anomalyco/tap/opencode"},
						"tap":      map[string]any{"name": "anomalyco/tap"},
					},
				).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, installReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(harness.readOwnedTaps()).To(ConsistOf("kilo-org/tap", "anomalyco/tap"))

			// Seed a second formula still installed from kilo-org/tap and a cask still installed from anomalyco/tap.
			harness.seedFormulae("Kilo-Org/tap/kilo", "kilo-org/tap/other-tool", "anomalyco/tap/opencode")
			harness.seedCasks("anomalyco/tap/other-cask")
			harness.resetLog()

			// Uninstall kilo -> kilo-org/tap is still used by other-tool, must NOT untap.
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "kilo",
					"packages": []string{"Kilo-Org/tap/kilo"},
					"tap":      map[string]any{"name": "Kilo-Org/tap"},
				}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("untap"))
			}
			Expect(harness.readOwnedTaps()).To(ConsistOf("kilo-org/tap", "anomalyco/tap"))

			// Uninstall opencode while anomalyco/tap/other-cask is still installed -> must NOT untap.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("untap"))
			}
			Expect(harness.readOwnedTaps()).To(ConsistOf("kilo-org/tap", "anomalyco/tap"))

			// Clear the extra cask so only settings.taps protects anomalyco/tap.
			harness.seedCasks()

			// Uninstall opencode with anomalyco/tap in settings.taps -> must NOT untap.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Settings(map[string]any{
					"taps": []map[string]any{{"name": "anomalyco/tap"}},
				}).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("untap"))
			}
			Expect(harness.readOwnedTaps()).To(ConsistOf("kilo-org/tap", "anomalyco/tap"))

			// Now remove opencode without settings.taps -> anomalyco/tap has no installed formulae/casks -> untap without --force.
			harness.resetLog()
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			var untapCalls [][]string
			for _, c := range harness.calls() {
				if len(c.Args) > 0 && c.Args[0] == "untap" {
					Expect(c.Args).NotTo(ContainElement("--force"))
					Expect(c.NonInteract).To(Equal("1"))
					untapCalls = append(untapCalls, c.Args)
				}
			}
			Expect(untapCalls).To(Equal([][]string{{"untap", "anomalyco/tap"}}))
			Expect(harness.readOwnedTaps()).To(ConsistOf("kilo-org/tap"))
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "repository",
				Action: "removed",
				Name:   "anomalyco/tap",
			}))
		})

		It("taps settings.taps before the first install on ensure-installed", func() {
			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Settings(map[string]any{
					"taps": []map[string]any{{"name": "corp/tools"}},
				}).
				Item(map[string]any{
					"id":       "ripgrep",
					"packages": []string{"ripgrep"},
					"formula":  true,
				}).
				Item(map[string]any{
					"id":       "ghostty",
					"packages": []string{"ghostty"},
					"cask":     true,
				}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())

			calls := harness.calls()
			tapIdx, firstInstallIdx, installs := -1, -1, 0
			for i, c := range calls {
				if len(c.Args) == 2 && c.Args[0] == "tap" && c.Args[1] == "corp/tools" {
					tapIdx = i
				}
				if len(c.Args) >= 2 && c.Args[0] == "install" {
					installs++
					if firstInstallIdx < 0 {
						firstInstallIdx = i
					}
				}
			}
			Expect(installs).To(Equal(2), "one install per selector group")
			Expect(tapIdx).To(BeNumerically(">=", 0))
			Expect(firstInstallIdx).To(BeNumerically(">", tapIdx))
		})

		It("reports a settings tap it added when every package was already installed", func() {
			harness.seedFormulae("ripgrep")
			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Settings(map[string]any{
					"taps": []map[string]any{{"name": "corp/tools"}},
				}).
				Item(map[string]any{
					"id":       "ripgrep",
					"packages": []string{"ripgrep"},
				}).
				Build()
			results, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(results.Results).To(HaveLen(1))
			Expect(results.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(results.Results[0].Changes).To(ContainElement(sdk.Change{Kind: "repository", Action: "added", Name: "corp/tools"}))
			Expect(harness.readOwnedTaps()).To(ConsistOf("corp/tools"))
		})
	})

	Describe("concurrent install and uninstall of the same DevEx-owned tap", func() {
		It("holds the tap ownership lock across the install so a concurrent uninstall cannot untap it", func() {
			tapItem := func(id, pkg string) map[string]any {
				return map[string]any{
					"id":       id,
					"packages": []string{pkg},
					"tap":      map[string]any{"name": "acme/tap"},
				}
			}

			// DevEx owns acme/tap, and bar is the only package installed from it.
			_, err := sdktest.RunProvider(context.Background(), plugin,
				sdktest.NewRequest(sdk.CommandInstall).Item(tapItem("bar", "acme/tap/bar")).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(harness.readOwnedTaps()).To(ConsistOf("acme/tap"))
			harness.resetLog()

			// Run 1 installs foo from the same tap and stops inside brew install.
			Expect(os.WriteFile(filepath.Join(harness.stateDir, "install-gate"), nil, 0o600)).To(Succeed())
			installDone := make(chan error, 1)
			installExited := make(chan struct{})
			// Release a held install even when the spec fails early, and let the
			// fake brew exit before the temp dir it polls is removed.
			DeferCleanup(func() {
				_ = os.WriteFile(filepath.Join(harness.stateDir, "install-release"), nil, 0o600)
				Eventually(installExited, "10s").Should(BeClosed())
			})
			go func() {
				defer GinkgoRecover()
				defer close(installExited)
				_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(),
					sdktest.NewRequest(sdk.CommandInstall).Item(tapItem("foo", "acme/tap/foo")).Build())
				installDone <- err
			}()
			Eventually(filepath.Join(harness.stateDir, "install-started"), "10s", "20ms").Should(BeAnExistingFile())

			// Run 2 uninstalls bar, the last package installed from acme/tap.
			uninstallDone := make(chan error, 1)
			go func() {
				defer GinkgoRecover()
				_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(),
					sdktest.NewRequest(sdk.CommandUninstall).Item(tapItem("bar", "acme/tap/bar")).Build())
				uninstallDone <- err
			}()

			// Once bar is gone, its tap cleanup must wait for the install that still needs the tap.
			Eventually(func() (string, error) {
				data, err := os.ReadFile(harness.pkgsFile)
				return string(data), err
			}, "10s", "20ms").ShouldNot(ContainSubstring("acme/tap/bar"))
			Consistently(uninstallDone, "500ms", "50ms").ShouldNot(Receive())
			Expect(harness.readOwnedTaps()).To(ConsistOf("acme/tap"))

			Expect(os.WriteFile(filepath.Join(harness.stateDir, "install-release"), nil, 0o600)).To(Succeed())
			Eventually(installDone, "10s").Should(Receive(BeNil()))
			Eventually(uninstallDone, "10s").Should(Receive(BeNil()))

			// foo now uses acme/tap, so the cleanup keeps it tapped and owned.
			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("untap"))
			}
			Expect(harness.readOwnedTaps()).To(ConsistOf("acme/tap"))
		})
	})

	Describe("uninstall when packages are already absent", func() {
		It("skips brew uninstall and reports not_installed for a fully absent item", func() {
			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "git",
					"packages": []string{"git"},
				}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "package",
				Action: "skipped",
				Name:   "git",
				Detail: map[string]any{"reason": "not installed"},
			}))
			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("uninstall"))
			}
		})

		It("still cleans up a DevEx-owned tap when the item package was already removed outside DevEx", func() {
			// Install through DevEx so anomalyco/tap is recorded as DevEx-owned.
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(harness.readOwnedTaps()).To(ConsistOf("anomalyco/tap"))

			// Simulate the user uninstalling the formula directly via brew.
			harness.seedFormulae()
			harness.resetLog()

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(resp.Results[0].Changes).To(ContainElements(
				sdk.Change{Kind: "package", Action: "skipped", Name: "anomalyco/tap/opencode", Detail: map[string]any{"reason": "not installed"}},
				sdk.Change{Kind: "repository", Action: "removed", Name: "anomalyco/tap"},
			))
			var untapCalls [][]string
			for _, c := range harness.calls() {
				Expect(c.Args[0]).NotTo(Equal("uninstall"))
				if len(c.Args) > 0 && c.Args[0] == "untap" {
					untapCalls = append(untapCalls, c.Args)
				}
			}
			Expect(untapCalls).To(Equal([][]string{{"untap", "anomalyco/tap"}}))
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		})

		It("removes only installed packages in a partially installed multi-package item", func() {
			harness.seedFormulae("ripgrep")

			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(map[string]any{
					"id":       "devtools",
					"packages": []string{"ripgrep", "fd"},
				}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{
				{Kind: "package", Action: "removed", Name: "ripgrep"},
				{Kind: "package", Action: "skipped", Name: "fd", Detail: map[string]any{"reason": "not installed"}},
			}))
			var uninstallCalls [][]string
			for _, c := range harness.calls() {
				if len(c.Args) > 0 && c.Args[0] == "uninstall" {
					uninstallCalls = append(uninstallCalls, c.Args)
				}
			}
			Expect(uninstallCalls).To(Equal([][]string{{"uninstall", "ripgrep"}}))
		})
	})

	Describe("tap-qualified cask token lookup", func() {
		It("queries the bare cask token in brew list --versions while keeping the tap-qualified name for install and uninstall", func() {
			orcaItem := map[string]any{
				"id":       "Orca",
				"packages": []string{"stablyai/orca/orca"},
				"cask":     true,
				"tap":      map[string]any{"name": "stablyai/orca"},
			}

			// Install uses the tap-qualified name.
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(orcaItem).
				Build())
			Expect(err).NotTo(HaveOccurred())
			var installArgs [][]string
			for _, c := range harness.calls() {
				if len(c.Args) > 0 && c.Args[0] == "install" {
					installArgs = append(installArgs, c.Args)
				}
			}
			Expect(installArgs).To(Equal([][]string{{"install", "--cask", "stablyai/orca/orca"}}))

			// is-installed with --cask queries bare token "orca" and reports installed.
			harness.resetLog()
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(orcaItem).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Orca", Status: sdk.StatusInstalled, Version: "1.0.0"}}))
			Expect(harness.calls()).To(HaveLen(1))
			Expect(harness.calls()[0].Args).To(Equal([]string{"list", "--versions", "--cask", "orca"}))

			// is-installed without selector queries formula with qualified name, then cask leg with bare token.
			harness.resetLog()
			unqualifiedItem := map[string]any{
				"id":       "Orca",
				"packages": []string{"stablyai/orca/orca"},
				"tap":      map[string]any{"name": "stablyai/orca"},
			}
			resp, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(unqualifiedItem).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Orca", Status: sdk.StatusInstalled, Version: "1.0.0"}}))
			Expect(harness.calls()).To(HaveLen(2))
			Expect(harness.calls()[0].Args).To(Equal([]string{"list", "--versions", "--formula", "stablyai/orca/orca"}))
			Expect(harness.calls()[1].Args).To(Equal([]string{"list", "--versions", "--cask", "orca"}))

			// ensure-installed recognizes Orca as already installed without re-installing.
			harness.resetLog()
			resp, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Item(orcaItem).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "Orca", Status: sdk.StatusAlreadyInstalled, Version: "1.0.0"}}))
			Expect(harness.calls()).To(HaveLen(1))
			Expect(harness.calls()[0].Args).To(Equal([]string{"list", "--versions", "--cask", "orca"}))

			// uninstall probes bare token, removes using tap-qualified name, and cleans up DevEx-owned tap.
			harness.resetLog()
			resp, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(orcaItem).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			var probeArgs, uninstallArgs, untapArgs [][]string
			for _, c := range harness.calls() {
				if len(c.Args) >= 2 && c.Args[0] == "list" && c.Args[1] == "--versions" {
					probeArgs = append(probeArgs, c.Args)
				}
				if len(c.Args) > 0 && c.Args[0] == "uninstall" {
					uninstallArgs = append(uninstallArgs, c.Args)
				}
				if len(c.Args) > 0 && c.Args[0] == "untap" {
					untapArgs = append(untapArgs, c.Args)
				}
			}
			Expect(probeArgs).To(Equal([][]string{{"list", "--versions", "--cask", "orca"}}))
			Expect(uninstallArgs).To(Equal([][]string{{"uninstall", "--cask", "stablyai/orca/orca"}}))
			Expect(untapArgs).To(Equal([][]string{{"untap", "stablyai/orca"}}))
			Expect(harness.readOwnedTaps()).To(BeEmpty())
		})
	})

	Describe("tap validation and tap-qualified packages", func() {
		It("rejects a tap-qualified package without a declared tap", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
				}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("anomalyco/tap"))
			Expect(harness.calls()).To(BeEmpty())
		})

		It("rejects a tap-qualified package with a mismatched tap", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "other/tap"},
				}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("anomalyco/tap"))
			Expect(harness.calls()).To(BeEmpty())
		})

		DescribeTable("rejects invalid tap names and non-HTTPS tap URLs",
			func(tap map[string]any) {
				req := sdktest.NewRequest(sdk.CommandInstall).
					Item(map[string]any{
						"id":       "tool",
						"packages": []string{"tool"},
						"tap":      tap,
					}).
					Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).To(HaveOccurred())
				Expect(harness.calls()).To(BeEmpty())
			},
			Entry("missing name", map[string]any{"url": "https://example.com/tap.git"}),
			Entry("no slash", map[string]any{"name": "justone"}),
			Entry("two slashes", map[string]any{"name": "a/b/c"}),
			Entry("homebrew- prefix not stripped", map[string]any{"name": "user/homebrew-tools"}),
			Entry("http url", map[string]any{"name": "user/tools", "url": "http://example.com/tap.git"}),
			Entry("ssh url", map[string]any{"name": "user/tools", "url": "ssh://git@example.com/tap.git"}),
			Entry("file url", map[string]any{"name": "user/tools", "url": "file:///tmp/tap"}),
			Entry("leading dash", map[string]any{"name": "-user/tools"}),
		)
	})

	Describe("plugin-wide settings environment and cask_options allowlist", func() {
		It("passes HOMEBREW_NO_ANALYTICS=1 when analytics is false without calling brew analytics off", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Settings(map[string]any{
					"analytics":      false,
					"no_auto_update": true,
				}).
				Item(map[string]any{
					"id":       "git",
					"packages": []string{"git"},
				}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())

			calls := harness.calls()
			Expect(calls).To(HaveLen(1))
			Expect(calls[0].Args).To(Equal([]string{"install", "git"}))
			Expect(calls[0].NoAnalytics).To(Equal("1"))
			Expect(calls[0].NoAutoUpdate).To(Equal("1"))
			Expect(calls[0].CaskOpts).To(BeEmpty())
		})

		It("forwards allowlisted cask_options via HOMEBREW_CASK_OPTS on every operation that can act on casks (all except --formula)", func() {
			caskOpts := []string{"--appdir=/Applications", "--fontdir=~/Library/Fonts", "--language=en", "--require-sha", "--no-binaries"}
			expectedEnv := "--appdir=/Applications --fontdir=~/Library/Fonts --language=en --require-sha --no-binaries"

			// install: formula omits HOMEBREW_CASK_OPTS; unqualified and --cask receive it.
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Settings(map[string]any{"cask_options": caskOpts}).
				Items(
					map[string]any{"id": "git", "packages": []string{"git"}, "formula": true},
					map[string]any{"id": "firefox", "packages": []string{"firefox"}},
					map[string]any{"id": "ghostty", "packages": []string{"ghostty"}, "cask": true},
				).
				Build())
			Expect(err).NotTo(HaveOccurred())

			calls := harness.calls()
			Expect(calls).To(HaveLen(3))
			Expect(calls[0].Args).To(Equal([]string{"install", "--formula", "git"}))
			Expect(calls[0].CaskOpts).To(BeEmpty())
			Expect(calls[1].Args).To(Equal([]string{"install", "firefox"}))
			Expect(calls[1].CaskOpts).To(Equal(expectedEnv))
			Expect(calls[2].Args).To(Equal([]string{"install", "--cask", "ghostty"}))
			Expect(calls[2].CaskOpts).To(Equal(expectedEnv))

			// ensure-installed install: unqualified and --cask receive HOMEBREW_CASK_OPTS; --formula does not.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Settings(map[string]any{"cask_options": caskOpts}).
				Items(
					map[string]any{"id": "ripgrep", "packages": []string{"ripgrep"}, "formula": true},
					map[string]any{"id": "zed", "packages": []string{"zed"}},
				).
				Build())
			Expect(err).NotTo(HaveOccurred())
			var ensureInstallCalls []fakeBrewCall
			for _, c := range harness.calls() {
				if len(c.Args) > 0 && c.Args[0] == "install" {
					ensureInstallCalls = append(ensureInstallCalls, c)
				}
			}
			Expect(ensureInstallCalls).To(HaveLen(2))
			Expect(ensureInstallCalls[0].Args).To(Equal([]string{"install", "--formula", "ripgrep"}))
			Expect(ensureInstallCalls[0].CaskOpts).To(BeEmpty())
			Expect(ensureInstallCalls[1].Args).To(Equal([]string{"install", "zed"}))
			Expect(ensureInstallCalls[1].CaskOpts).To(Equal(expectedEnv))

			// uninstall: --formula omits it; unqualified and --cask receive it.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Settings(map[string]any{"cask_options": caskOpts}).
				Items(
					map[string]any{"id": "git", "packages": []string{"git"}, "formula": true},
					map[string]any{"id": "firefox", "packages": []string{"firefox"}},
					map[string]any{"id": "ghostty", "packages": []string{"ghostty"}, "cask": true},
				).
				Build())
			Expect(err).NotTo(HaveOccurred())
			var uninstallCalls []fakeBrewCall
			for _, c := range harness.calls() {
				if len(c.Args) > 0 && c.Args[0] == "uninstall" {
					uninstallCalls = append(uninstallCalls, c)
				}
			}
			Expect(uninstallCalls).To(HaveLen(3))
			Expect(uninstallCalls[0].Args).To(Equal([]string{"uninstall", "--formula", "git"}))
			Expect(uninstallCalls[0].CaskOpts).To(BeEmpty())
			Expect(uninstallCalls[1].Args).To(Equal([]string{"uninstall", "firefox"}))
			Expect(uninstallCalls[1].CaskOpts).To(Equal(expectedEnv))
			Expect(uninstallCalls[2].Args).To(Equal([]string{"uninstall", "--cask", "ghostty"}))
			Expect(uninstallCalls[2].CaskOpts).To(Equal(expectedEnv))

			// upgrade (all packages, unqualified): receives HOMEBREW_CASK_OPTS.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).
				Settings(map[string]any{"cask_options": caskOpts}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(harness.calls()).To(HaveLen(1))
			Expect(harness.calls()[0].Args).To(Equal([]string{"upgrade"}))
			Expect(harness.calls()[0].CaskOpts).To(Equal(expectedEnv))

			// upgrade (all packages, --formula): omits HOMEBREW_CASK_OPTS.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).
				Settings(map[string]any{"cask_options": caskOpts, "formula": true}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(harness.calls()).To(HaveLen(1))
			Expect(harness.calls()[0].Args).To(Equal([]string{"upgrade", "--formula"}))
			Expect(harness.calls()[0].CaskOpts).To(BeEmpty())

			// upgrade (items): --formula omits it; unqualified and --cask receive it.
			harness.resetLog()
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).
				Settings(map[string]any{"cask_options": caskOpts}).
				Items(
					map[string]any{"id": "ripgrep", "packages": []string{"ripgrep"}, "formula": true},
					map[string]any{"id": "zed", "packages": []string{"zed"}},
					map[string]any{"id": "ghostty", "packages": []string{"ghostty"}, "cask": true},
				).
				Build())
			Expect(err).NotTo(HaveOccurred())
			calls = harness.calls()
			Expect(calls).To(HaveLen(3))
			Expect(calls[0].Args).To(Equal([]string{"upgrade", "--formula", "ripgrep"}))
			Expect(calls[0].CaskOpts).To(BeEmpty())
			Expect(calls[1].Args).To(Equal([]string{"upgrade", "zed"}))
			Expect(calls[1].CaskOpts).To(Equal(expectedEnv))
			Expect(calls[2].Args).To(Equal([]string{"upgrade", "--cask", "ghostty"}))
			Expect(calls[2].CaskOpts).To(Equal(expectedEnv))
		})

		DescribeTable("rejects disallowed cask_options without running brew",
			func(opt string) {
				req := sdktest.NewRequest(sdk.CommandInstall).
					Settings(map[string]any{
						"cask_options": []string{opt},
					}).
					Item(map[string]any{
						"id":       "ghostty",
						"packages": []string{"ghostty"},
						"cask":     true,
					}).
					Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).To(HaveOccurred())
				Expect(harness.calls()).To(BeEmpty())
			},
			Entry("no-quarantine", "--no-quarantine"),
			Entry("force", "--force"),
			Entry("adopt", "--adopt"),
			Entry("empty appdir", "--appdir="),
			Entry("appdir with spaces", "--appdir=/tmp/my apps"),
			Entry("appdir path traversal", "--appdir=/tmp/../etc"),
			Entry("unknown dir option", "--evildir=/tmp"),
			Entry("unsupported binarydir option", "--binarydir=/usr/local/bin"),
			Entry("shell injection in language", "--language=en;id"),
		)
	})

	Describe("dry-run and describe", func() {
		It("plans tap and package changes on dry-run without running brew", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Settings(map[string]any{
					"taps": []map[string]any{{"name": "corp/tools", "url": "https://git.corp.example/tools.git"}},
				}).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				DryRun(true).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(harness.calls()).To(BeEmpty())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[0].Changes).To(ContainElements(
				sdk.Change{Kind: "repository", Action: "tap", Name: "corp/tools", Detail: map[string]any{"url": "https://git.corp.example/tools.git"}},
				sdk.Change{Kind: "repository", Action: "tap", Name: "anomalyco/tap"},
				sdk.Change{Kind: "package", Action: "install", Name: "anomalyco/tap/opencode"},
			))

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Validate()).To(Succeed())
			Expect(desc.Actions).To(ContainElements(
				WithTransform(func(a sdk.PlannedAction) [2]string { return [2]string{string(a.Kind), a.Target} }, Equal([2]string{string(sdk.ActionRepository), "corp/tools"})),
				WithTransform(func(a sdk.PlannedAction) [2]string { return [2]string{string(a.Kind), a.Target} }, Equal([2]string{string(sdk.ActionRepository), "anomalyco/tap"})),
				WithTransform(func(a sdk.PlannedAction) [2]string { return [2]string{string(a.Kind), a.Target} }, Equal([2]string{string(sdk.ActionPackage), "anomalyco/tap/opencode"})),
			))
			Expect(harness.calls()).To(BeEmpty())

			ensureReq := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Settings(map[string]any{
					"taps": []map[string]any{{"name": "corp/tools"}},
				}).
				Item(map[string]any{
					"id":       "opencode",
					"packages": []string{"anomalyco/tap/opencode"},
					"tap":      map[string]any{"name": "anomalyco/tap"},
				}).
				DryRun(true).
				Build()
			ensureResp, err := sdktest.RunProvider(context.Background(), plugin, ensureReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(ensureResp.Results).To(HaveLen(1))
			Expect(ensureResp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(ensureResp.Results[0].Changes).To(ContainElements(
				sdk.Change{Kind: "repository", Action: "tap", Name: "corp/tools"},
				sdk.Change{Kind: "repository", Action: "tap", Name: "anomalyco/tap"},
			))
			Expect(harness.calls()).To(BeEmpty())
		})
	})

	Describe("schema annotations", func() {
		It("publishes item and settings schemas with x-devex-source annotations on tap fields", func() {
			info := plugin.Info()
			Expect(info.Schemas).To(ConsistOf("item", "settings"))
			Expect(info.Capabilities).To(ContainElement(sdk.CapabilityBatchInstall))

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).NotTo(BeEmpty())

			var doc map[string]any
			Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
			props := doc["properties"].(map[string]any)

			itemProps := props["item"].(map[string]any)["properties"].(map[string]any)
			tapProps := itemProps["tap"].(map[string]any)["properties"].(map[string]any)
			Expect(tapProps["name"].(map[string]any)[sdk.AnnotationSource]).To(Equal("tap"))
			Expect(tapProps["url"].(map[string]any)[sdk.AnnotationSource]).To(Equal("url"))

			settingsProps := props["settings"].(map[string]any)["properties"].(map[string]any)
			tapsItemProps := settingsProps["taps"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
			Expect(tapsItemProps["name"].(map[string]any)[sdk.AnnotationSource]).To(Equal("tap"))
			Expect(tapsItemProps["url"].(map[string]any)[sdk.AnnotationSource]).To(Equal("url"))
			for _, k := range []string{"analytics", "no_auto_update", "cask_options", "enabled"} {
				Expect(settingsProps).To(HaveKey(k))
			}
		})
	})
})
