package tui

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Installed binary detection", func() {
	var home, pathDir string

	writeExecutable := func(dir, name string, mode os.FileMode) {
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		if runtime.GOOS == "windows" && mode&0o111 != 0 && filepath.Ext(name) == "" {
			name += ".exe"
		}
		Expect(os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), mode)).To(Succeed())
	}
	scriptApp := func(opt types.InstallOption) types.CrossPlatformApp {
		if opt.Provider == "" {
			opt.Provider = "curlpipe"
		}
		return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{opt}}
	}

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		pathDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", pathDir)
	})

	It("skips a script-installed app whose executable is on PATH", func() {
		writeExecutable(pathDir, "mise", 0o755)
		app := scriptApp(types.InstallOption{
			Verify: types.Verify{Binary: "mise"},
			Config: map[string]any{"options": map[string]any{"url": "https://mise.run"}},
		})
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{app})).To(HaveKey("tool"))
	})

	It("finds executables in ~/.local/bin even when it is not on PATH yet", func() {
		writeExecutable(filepath.Join(home, ".local", "bin"), "mise", 0o755)
		app := scriptApp(types.InstallOption{Verify: types.Verify{Binary: "mise"}})
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{app})).To(HaveKey("tool"))
	})

	It("checks the app's destination and declared path entries", func() {
		appImageName := "Tool.AppImage"
		if runtime.GOOS == "windows" {
			appImageName = "Tool.exe"
		}
		writeExecutable(filepath.Join(home, "Applications"), appImageName, 0o755)
		writeExecutable(filepath.Join(home, "opt", "tool", "bin"), "nvim", 0o755)
		appimage := scriptApp(types.InstallOption{
			Provider: "appimage",
			Verify:   types.Verify{Binary: appImageName},
			Config:   map[string]any{"options": map[string]any{"destination": "~/Applications/"}},
		})
		tarball := scriptApp(types.InstallOption{
			Verify: types.Verify{Binary: "nvim"},
			Hooks:  types.Hooks{PostInstall: []types.InstallCommand{{Path: []string{filepath.Join(home, "opt", "tool", "bin")}}}},
		})
		tarball.Name = "tarball"
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{appimage, tarball})).To(SatisfyAll(HaveKey("tool"), HaveKey("tarball")))
	})

	It("treats curl-minimal's curl as satisfying the shipped curl dependency on RHEL", func() {
		defer types.PinCatalogOSForTesting("linux")()
		defer types.PinCatalogPlatformForTesting(platform.DetectionResult{Distribution: "rhel", Version: "9.6", Architecture: "amd64"})()
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "curl.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var curl types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &curl)).To(Succeed())
		Expect(curl.SelectedOption().Provider).To(Equal("dnf"))
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{curl})).NotTo(HaveKey("curl"))

		writeExecutable(pathDir, "curl", 0o755)
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{curl})).To(HaveKey("curl"))
	})

	It("installs when the executable is missing or not executable", func() {
		writeExecutable(pathDir, "mise", 0o644)
		app := scriptApp(types.InstallOption{Verify: types.Verify{Binary: "mise"}})
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{app})).NotTo(HaveKey("tool"))
	})

	It("leaves script apps without a declared executable in the plan", func() {
		writeExecutable(pathDir, "tool", 0o755)
		app := scriptApp(types.InstallOption{Config: map[string]any{"options": map[string]any{"url": "https://example.com/install.sh"}}})
		Expect(InstalledApps(context.Background(), []types.CrossPlatformApp{app})).NotTo(HaveKey("tool"))
	})
})
