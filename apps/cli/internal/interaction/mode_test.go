package interaction_test

import (
	"bytes"
	"os"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/interaction"
)

var _ = Describe("Interaction mode", func() {
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		interaction.BindEnvironment()
	})

	DescribeTable("honors the environment opt-outs", func(key string) {
		Expect(interaction.IsInteractiveMode()).To(BeTrue())
		GinkgoT().Setenv(key, "1")
		Expect(interaction.IsInteractiveMode()).To(BeFalse())
	},
		Entry("DEVEX_NONINTERACTIVE", "DEVEX_NONINTERACTIVE"),
		Entry("DEVEX_NON_INTERACTIVE", "DEVEX_NON_INTERACTIVE"),
	)

	// A write to viper here ends the whole test process with Go's "concurrent
	// map writes" error, with or without the race detector.
	It("can be asked from several goroutines at once", func() {
		GinkgoT().Setenv("DEVEX_NONINTERACTIVE", "1")
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer GinkgoRecover()
				<-start
				for range 10000 {
					if interaction.IsInteractiveMode() {
						Fail("the opt-out was not honored")
					}
				}
			}()
		}
		close(start)
		wg.Wait()
	})

	Describe("HasTerminal", func() {
		It("returns false when no controlling terminal is attached (both pipes or non-files)", func() {
			r, w, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = r.Close()
				_ = w.Close()
			})
			Expect(interaction.HasTerminal(r, w)).To(BeFalse())
			Expect(interaction.HasTerminal(strings.NewReader(""), &bytes.Buffer{})).To(BeFalse())
		})

		It("returns false when stdout is piped even though stdin is a terminal", func() {
			in, out, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = in.Close()
				_ = out.Close()
			})
			DeferCleanup(interaction.SetTerminalFileCheckForTest(func(f *os.File) bool {
				return f == in
			}))
			Expect(interaction.HasTerminal(in, out)).To(BeFalse())
		})

		It("returns false when stdin is piped even though stdout is a terminal", func() {
			in, out, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = in.Close()
				_ = out.Close()
			})
			DeferCleanup(interaction.SetTerminalFileCheckForTest(func(f *os.File) bool {
				return f == out
			}))
			Expect(interaction.HasTerminal(in, out)).To(BeFalse())
		})

		It("returns true only when both stdin and stdout are terminals", func() {
			in, out, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = in.Close()
				_ = out.Close()
			})
			DeferCleanup(interaction.SetTerminalFileCheckForTest(func(f *os.File) bool {
				return f == in || f == out
			}))
			Expect(interaction.HasTerminal(in, out)).To(BeTrue())
		})
	})
})
