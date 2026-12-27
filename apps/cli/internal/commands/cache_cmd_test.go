package commands_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Cache command", func() {
	var (
		settings config.CrossPlatformSettings
		cacheDir string
	)
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings = config.CrossPlatformSettings{HomeDir: home}
		cacheDir = devexpaths.ForHome(home).Cache
	})
	run := func(args ...string) (string, error) {
		cmd := commands.NewCacheCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs(args)
		return captureCmdStdout(cmd.Execute)
	}
	// writeEntry records one entry, created in 2020, in the cache index.
	writeEntry := func(key string) string {
		file := filepath.Join(cacheDir, "downloads", key)
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("0123456789"), 0o600)).To(Succeed())
		index := `{"entries":{"` + key + `":{"key":"` + key + `","type":"download","path":"` + filepath.ToSlash(file) + `","size":10,"checksum":"abc",` +
			`"created_at":"2020-01-01T00:00:00Z","last_used":"2020-01-01T00:00:00Z","usage_count":1}},"version":"1.0.0","total_size":10,"total_count":1}`
		Expect(os.WriteFile(filepath.Join(cacheDir, "index.json"), []byte(index), 0o600)).To(Succeed())
		return file
	}

	It("lists an entry whose recorded checksum is short", func() {
		writeEntry("tool")
		output, err := run("list", "--verbose")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("abc..."))
	})
})
