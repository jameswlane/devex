package commands_test

import (
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/cache"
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
		// A suite running as root must not clear the machine's own cache.
		DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Join(home, "system"), false))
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

	// The specs run without a terminal and without --no-tui.
	It("cleans up and says what it removed", func() {
		file := writeEntry("old-tool")
		output, err := run("cleanup")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("Cache cleanup completed"), ContainSubstring("Entries removed: 1"), ContainSubstring("Space freed: 10 B")))
		Expect(file).NotTo(BeAnExistingFile())
	})

	It("rejects an invalid age", func() {
		_, err := run("cleanup", "--max-age", "7d")
		Expect(err).To(MatchError(ContainSubstring("invalid max-age format")))
	})

	DescribeTable("previews a cleanup without creating files", func(args ...string) {
		output, err := run(append([]string{"cleanup", "--dry-run"}, args...)...)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("Dry run mode"), ContainSubstring("Current cache size: 0 B")))
		Expect(cacheDir).NotTo(BeADirectory())
	}, Entry("by default"), Entry("with --no-tui", "--no-tui"))

	It("says how to clear the downloads of system-wide installs", func() {
		output, err := run("clear", "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("sudo"))

		system := GinkgoT().TempDir()
		artifact := filepath.Join(system, strings.Repeat("ab", 32))
		Expect(os.WriteFile(artifact, []byte("data"), 0o600)).To(Succeed())
		DeferCleanup(cache.SetSystemArtifactsForTest(system, false))
		output, err = run("clear", "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring(system), ContainSubstring("sudo devex cache clear")))

		DeferCleanup(cache.SetSystemArtifactsForTest(system, true))
		output, err = run("clear", "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("sudo"))
		Expect(artifact).NotTo(BeAnExistingFile())
	})

	It("shows recorded metrics", func() {
		file := filepath.Join(cacheDir, "performance", "docker_1.json")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte(`{"application_name":"docker","install_method":"apt","success":true}`), 0o600)).To(Succeed())
		output, err := run("metrics", "docker")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchRegexp(`(?m)^docker\s+apt\s`))
	})
})

var _ = Describe("config export", func() {
	It("writes the file without --no-tui", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		output := filepath.Join(home, "export.yaml")
		cmd := commands.NewConfigCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
		cmd.SetArgs([]string{"export", "--output", output})

		_, err := captureCmdStdout(cmd.Execute)

		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(BeAnExistingFile())
	})
})
