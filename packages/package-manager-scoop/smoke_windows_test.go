//go:build windows

package main_test

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-scoop"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// The smoke test installs and removes a real package with the real Scoop.
// Run it from a normal, non-administrator PowerShell:
//
//	$env:DEVEX_SCOOP_SMOKE = "1"; go test -count=1 -v ./...
//
// DEVEX_SCOOP_SMOKE_APP picks the package (default: jq). The test skips if that
// package is already installed, so it never removes software it did not install.
var _ = Describe("Scoop smoke test", Ordered, func() {
	var (
		plugin *main.ScoopPlugin
		app    string
	)

	BeforeAll(func() {
		if os.Getenv("DEVEX_SCOOP_SMOKE") != "1" {
			Skip("set DEVEX_SCOOP_SMOKE=1 to install and remove a real Scoop package")
		}
		app = os.Getenv("DEVEX_SCOOP_SMOKE_APP")
		if app == "" {
			app = "jq"
		}
		plugin = main.NewScoopPlugin()
		Expect(plugin.IsAvailable()).To(BeTrue(), "scoop must be on PATH")

		// is-installed calls a failed install missing, but the package is still there.
		export, err := exec.Command("scoop", "export").Output()
		Expect(err).NotTo(HaveOccurred(), "scoop export failed")
		Expect(string(export)).To(ContainSubstring(`"apps"`))
		name := regexp.QuoteMeta(app[strings.LastIndexByte(app, '/')+1:])
		if regexp.MustCompile(`(?i)"Name":\s*"` + name + `"`).Match(export) {
			Skip(app + " is already installed; choose an absent package with DEVEX_SCOOP_SMOKE_APP")
		}
		DeferCleanup(func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUninstall, nil, scoopItems(app)...))
			Expect(err).NotTo(HaveOccurred(), "remove what the smoke test installed")
		})
	})

	It("installs, verifies, upgrades as no-op, and uninstalls the package", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, nil, scoopItems(app)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		resp, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandIsInstalled, nil, scoopItems(app)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())

		resp, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, nil, scoopItems(app)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))

		resp, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUpgrade, nil, scoopItems(app)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))

		resp, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUninstall, nil, scoopItems(app)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))

		resp, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandIsInstalled, nil, scoopItems(app)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{app}))
	})
})
