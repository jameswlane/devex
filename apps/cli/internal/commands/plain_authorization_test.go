//go:build !windows

package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Specs never consult host sudo credentials unless they ask for the real check.
var _ = BeforeEach(func() {
	previous := authorizeApplicationInstall
	authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
	DeferCleanup(func() { authorizeApplicationInstall = previous })
})

var _ = Describe("Plain install sudo authorization", func() {
	It("fails before an app's own steps with the sudo -v guidance when credentials are missing", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "darwin" {
			Skip("root and macOS do not use the sudo pre-authorization")
		}
		authorizeApplicationInstall = tui.AuthorizeInstallation
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})

		oldPrepare, oldInstall, oldBatch := prepareApplicationInstallers, installApplication, preparePackageBatch
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, preparePackageBatch = oldPrepare, oldInstall, oldBatch
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		calls := 0
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			calls++
			return nil
		}

		// The Proton VPN case: a curlpipe script option that runs `sudo dpkg -i`.
		app := types.CrossPlatformApp{Name: "protonvpn", Install: []types.InstallOption{{
			Provider: "curlpipe",
			Config:   map[string]any{"url": "https://example.com/install.sh"},
		}}}
		var output bytes.Buffer
		err := runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{app}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)

		Expect(errors.Is(err, tui.ErrSudoAuthorization)).To(BeTrue())
		Expect(output.String()).To(ContainSubstring("run `sudo -v` and retry"))
		Expect(calls).To(BeZero())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "-v"}}, {Args: []string{"-n", "true"}}}))
	})

	It("skips the check for an app that needs no elevation", func() {
		authorizeApplicationInstall = tui.AuthorizeInstallation
		recorder := sdktest.NewRecorder(GinkgoT())
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = oldPrepare, oldInstall })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			return nil
		}

		app := types.CrossPlatformApp{Name: "rg", Install: []types.InstallOption{{Provider: "curlpipe", Scope: "user", Config: map[string]any{"url": "https://example.com/install.sh"}}}}
		var output bytes.Buffer
		Expect(runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{app}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)).To(Succeed())
		Expect(output.String()).To(ContainSubstring("installed rg"))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})
})
