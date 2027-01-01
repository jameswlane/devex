package main_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("APT availability before switching channels", func() {
	It("simulates only source-free items against populated lists and reports the missing package", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get")
		plugin := main.NewAPTPlugin()
		lists := GinkgoT().TempDir()
		plugin.SetListsDir(lists)
		GinkgoT().Setenv("DEVEX_PRE_INSTALL_HOOKS", "")
		args := []string{"--simulate", "install", "--", "git", "missing"}
		recorder.Script("apt-get", args, sdktest.Response{ExitCode: 100, Stderr: "E: Unable to locate package missing\n"})
		sources := []main.APTSource{{Name: "vendor", URI: "https://example.org/deb", Suites: []string{"stable"}, Components: []string{"main"}, KeyURL: "https://example.org/key.asc", KeyFingerprint: "0123456789012345678901234567890123456789"}}
		item := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "probe", Packages: args[3:]}}
		run := func(settings main.APTSettings) sdk.Result {
			req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(item).Settings(settings).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(resp.Results).To(HaveLen(1), "%v", err)
			return resp.Results[0]
		}
		Expect(run(main.APTSettings{}).Status).To(Equal(sdk.StatusPlanned))
		Expect(os.WriteFile(filepath.Join(lists, "main_Packages"), []byte("Package: git\n"), 0600)).To(Succeed())
		Expect(run(main.APTSettings{Sources: sources}).Status).To(Equal(sdk.StatusPlanned))
		item.Sources = sources
		Expect(run(main.APTSettings{}).Status).To(Equal(sdk.StatusPlanned))
		item.Sources = nil
		GinkgoT().Setenv("DEVEX_PRE_INSTALL_HOOKS", "1")
		Expect(run(main.APTSettings{}).Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		GinkgoT().Setenv("DEVEX_PRE_INSTALL_HOOKS", "")
		result := run(main.APTSettings{})
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Error).To(ContainSubstring("missing"))
		Expect(result.Error).To(ContainSubstring("sudo apt-get update"))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: args}}))
		for _, reason := range []string{"Package 'missing' has no installation candidate", "Version '9' for 'missing' was not found", "Release 'new' for 'missing' was not found"} {
			recorder.Script("apt-get", args, sdktest.Response{ExitCode: 100, Stderr: "E: " + reason + "\n"})
			Expect(run(main.APTSettings{}).Error).To(HavePrefix(reason + ". "))
		}
		recorder.Script("apt-get", args, sdktest.Response{ExitCode: 100, Stderr: "E: Unable to correct problems, you have held broken packages.\n"})
		Expect(run(main.APTSettings{}).Status).To(Equal(sdk.StatusPlanned))
		item.Packages = []string{"git"}
		Expect(run(main.APTSettings{}).Status).To(Equal(sdk.StatusPlanned))
	})
})
