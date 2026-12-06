package sdktest_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Protocol v2 test harness", func() {
	It("builds requests and executes an in-process provider", func() {
		provider := sdk.NewProvider[sdk.PackagesItem, map[string]any](sdk.PluginInfo{
			Name:    "harness-demo",
			Version: "1.0.0",
		})
		provider.Handle(sdk.CommandInstall, func(_ context.Context, cc *sdk.CommandContext, items []sdk.PackagesItem, settings map[string]any) ([]sdk.Result, error) {
			cc.Progress("git", "installing git", 50)
			return []sdk.Result{{
				Item:    items[0].ID,
				Status:  sdk.StatusInstalled,
				Version: "2.43",
				Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: items[0].Packages[0], Detail: settings}},
			}}, nil
		})

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Settings(map[string]any{"update": true}).
			DryRun(false).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), provider, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Progress).To(HaveLen(1))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Changes[0].Detail["update"]).To(BeTrue())
	})

	It("executes a plugin binary out-of-process and reads --plugin-info", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		bin := filepath.Join(GinkgoT().TempDir(), "devex-plugin-demo")
		script := `#!/bin/sh
if [ "$1" = --plugin-info ]; then
  echo '{"api_version":2,"name":"demo","version":"1.2.3","provides":["demo"]}'
  exit 0
fi
printf '%s\n' '{"type":"result","item":"pkg","status":"installed","version":"1.0"}' >> "$4"
`
		Expect(os.WriteFile(bin, []byte(script), 0o700)).To(Succeed())

		info, err := sdktest.PluginInfo(context.Background(), bin)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.APIVersion).To(Equal(2))
		Expect(info.Provides).To(Equal([]string{"demo"}))

		req := sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "pkg"}).Build()
		resp, err := sdktest.RunBinary(context.Background(), bin, req, sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Version).To(Equal("1.0"))
	})
})
