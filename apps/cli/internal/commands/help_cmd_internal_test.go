package commands

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Help through the root command", func() {
	var (
		terminalChecks   int
		registryRequests atomic.Int32
		home             string
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM", "DEVEX_CONFIG"} {
			GinkgoT().Setenv(key, "")
		}
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		registryRequests.Store(0)
		registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			registryRequests.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
		// Help looks for a terminal only once nothing has ruled prompting out.
		// Reporting none keeps the help browser from starting either way.
		terminalChecks = 0
		original := isTerminal
		isTerminal = func() bool { terminalChecks++; return false }
		DeferCleanup(func() { isTerminal = original })
	})

	run := func(args ...string) string {
		var output bytes.Buffer
		cmd := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{})
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		cmd.SetArgs(args)
		Expect(cmd.Execute()).To(Succeed())
		return output.String()
	}

	help := func(args ...string) {
		Expect(run(append([]string{"help"}, args...)...)).To(ContainSubstring("Available Commands:"))
	}

	write := func(path, content string) string {
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
		return path
	}

	standardFile := func(content string) string {
		return write(filepath.Join(devexpaths.ForHome(home).Config, "config.yaml"), content)
	}

	chosenFile := func(content string) string {
		return write(filepath.Join(home, "chosen.yaml"), content)
	}

	It("may prompt when nothing opts out", func() {
		help()
		Expect(terminalChecks).To(Equal(1))
	})

	DescribeTable("honors the environment opt-outs", func(key string) {
		GinkgoT().Setenv(key, "1")
		help()
		Expect(terminalChecks).To(BeZero())
	},
		Entry("DEVEX_NONINTERACTIVE", "DEVEX_NONINTERACTIVE"),
		Entry("DEVEX_NON_INTERACTIVE", "DEVEX_NON_INTERACTIVE"),
	)

	Context("with non-interactive in the config file", func() {
		It("honors the standard file", func() {
			standardFile("non-interactive: true\n")
			help()
			Expect(terminalChecks).To(BeZero())
		})

		It("honors the file chosen with --config", func() {
			help("--config", chosenFile("non-interactive: true\n"))
			Expect(terminalChecks).To(BeZero())
		})

		It("honors the file chosen with DEVEX_CONFIG", func() {
			GinkgoT().Setenv("DEVEX_CONFIG", chosenFile("non-interactive: true\n"))
			help()
			Expect(terminalChecks).To(BeZero())
		})

		It("reads only the file --config names", func() {
			GinkgoT().Setenv("DEVEX_CONFIG", standardFile("non-interactive: true\n"))
			help("--config", chosenFile("quiet: true\n"))
			Expect(terminalChecks).To(Equal(1))
		})

		It("lets the flag override the file", func() {
			standardFile("non-interactive: true\n")
			help("--non-interactive=false")
			Expect(terminalChecks).To(Equal(1))
		})

		It("lets the environment override the file", func() {
			standardFile("non-interactive: true\n")
			GinkgoT().Setenv("DEVEX_NONINTERACTIVE", "0")
			help()
			Expect(terminalChecks).To(Equal(1))
		})

		It("still counts when another setting is invalid", func() {
			standardFile("non-interactive: true\nlog-level: loud\n")
			help()
			Expect(terminalChecks).To(BeZero())
		})

		DescribeTable("honors it for topics", func(args ...string) {
			standardFile("non-interactive: true\n")
			Expect(run(args...)).To(ContainSubstring("Frequently Asked Questions"))
			Expect(terminalChecks).To(BeZero())
		},
			Entry("by name", "help", "faq"),
			Entry("by search", "help", "--search", "faq"),
		)
	})

	It("works with a broken config file", func() {
		standardFile("non-interactive: [\n")
		help()
		Expect(terminalChecks).To(Equal(1))
	})

	It("works when the chosen config file is missing", func() {
		help("--config", filepath.Join(home, "missing.yaml"))
		Expect(terminalChecks).To(Equal(1))
	})

	DescribeTable("creates no files and contacts no registry", func(args ...string) {
		standardFile("non-interactive: true\n")
		run(args...)
		var files []string
		Expect(filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				files = append(files, filepath.Base(path))
			}
			return err
		})).To(Succeed())
		Expect(files).To(ConsistOf("config.yaml"))
		Expect(registryRequests.Load()).To(BeZero())
	},
		Entry("help", "help"),
		Entry("contextual help", "init", "--help-context"),
	)

	DescribeTable("shows contextual help", func(content string, flag string, checks int) {
		standardFile(content)
		Expect(run("init", "--help-context", flag)).To(ContainSubstring("devex init"))
		Expect(terminalChecks).To(Equal(checks))
	},
		Entry("without prompting when the file says so", "non-interactive: true\n", "--quiet", 0),
		Entry("with a flag that overrides the file", "non-interactive: true\n", "--non-interactive=false", 1),
		Entry("with a broken config file", "non-interactive: [\n", "--quiet", 1),
	)
})
