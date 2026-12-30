package gitplugin_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Missing tool-git", func() {
	var pluginDir string

	// Health reads the identity, integrity reads the excludes file and undo
	// restores a recorded value; all three need the same installed provider.
	calls := map[string]func() error{
		"health":    func() error { _, err := gitplugin.ReadIdentity(context.Background()); return err },
		"integrity": func() error { _, err := gitplugin.ExcludesFile(context.Background()); return err },
		"undo": func() error {
			_, err := gitplugin.Restore(context.Background(), "user.name", "Ada", "", false)
			return err
		},
	}
	installHint := "install it with 'devex plugin install tool-git'"
	updateHint := "'devex plugin update tool-git' when it's older than " + gitplugin.MinVersion

	expectHint := func() {
		for name, call := range calls {
			err := call()
			Expect(err).To(HaveOccurred(), name)
			Expect(err.Error()).To(ContainSubstring(installHint), name)
			Expect(err.Error()).To(ContainSubstring(updateHint), name)
			Expect(err.Error()).NotTo(ContainSubstring("plugin directory"), name)
			Expect(err.Error()).NotTo(ContainSubstring("without --skip-plugin-download"), name)
		}
	}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		original := sdk.NewPrivilegeResolver
		resolver := original()
		resolver.Elevated = false
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		viper.Reset()
		DeferCleanup(viper.Reset)
		dataDir := filepath.Join(home, "data")
		GinkgoT().Setenv("DEVEX_DATA_DIR", dataDir)
		pluginDir = filepath.Join(dataDir, "plugins")
	})

	It("gives the install hint when the plugin folder does not exist", func() {
		_, err := os.Stat(pluginDir)
		Expect(os.IsNotExist(err)).To(BeTrue())
		expectHint()
	})

	It("gives the install hint when the plugin folder is empty", func() {
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
		expectHint()
	})

	installToolGit := func(version string) {
		GinkgoHelper()
		if runtime.GOOS == "windows" {
			Skip("shell plugin fixture requires a POSIX host")
		}
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
		info, err := json.Marshal(sdk.PluginInfo{APIVersion: sdk.APIVersion, Name: gitplugin.Name, Version: version})
		Expect(err).NotTo(HaveOccurred())
		script := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n printf '%s\\n' '" + string(info) + "'\n exit 0\nfi\necho '{\"type\":\"result\",\"item\":\"get\",\"status\":\"installed\",\"data\":{\"name\":\"Ada\",\"name_set\":true}}' > \"$4\"\n"
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-"+gitplugin.Name), []byte(script), 0o755)).To(Succeed())
	}

	It("gives the same hint when the installed tool-git is older than required", func() {
		installToolGit("0.1.0")
		expectHint()
		Expect(calls["health"]()).To(MatchError(ContainSubstring("tool-git is older than the required " + gitplugin.MinVersion)))
	})

	It("needs a newer tool-git for the user behind sudo only", func() {
		installToolGit("0.6.4")
		Expect(gitplugin.ReadIdentity(context.Background())).To(Equal(gitplugin.Identity{Name: "Ada", NameSet: true}))

		home := GinkgoT().TempDir()
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), home, "alice", os.Geteuid()+100, os.Getegid()+100))
		for name, call := range calls {
			Expect(call()).To(MatchError(And(ContainSubstring("tool-git is older than the required 0.6.5"), ContainSubstring("older than 0.6.5)"))), name)
		}

		installToolGit("0.6.5")
		Expect(gitplugin.ReadIdentity(context.Background())).To(Equal(gitplugin.Identity{Name: "Ada", NameSet: true}))
	})
})
