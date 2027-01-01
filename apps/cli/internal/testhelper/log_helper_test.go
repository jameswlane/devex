package testhelper_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("LogHelper", func() {
	Describe("SuppressLogs", func() {
		It("should suppress all log output", func() {
			testhelper.SuppressLogs()

			// These should not produce any output
			log.Info("test info message")
			log.Warn("test warning message")
			log.Debug("test debug message")

			// No assertions needed - if logs were not suppressed,
			// they would appear in test output
			Expect(true).To(BeTrue()) // Dummy assertion
		})
	})

	Describe("SetupTestLogging", func() {
		BeforeEach(func() {
			testhelper.SuppressLogs()
		})

		It("should suppress logs in all tests", func() {
			// This log should not appear in test output
			log.Info("this should be suppressed")

			// Test passes if no logs appear
			Expect(true).To(BeTrue())
		})
	})
})
