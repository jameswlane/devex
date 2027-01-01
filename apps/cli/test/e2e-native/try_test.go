//go:build e2e

package e2enative_test

import (
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("devex try says that it can't show how a configuration works here",
	func(args ...string) {
		system, machine := "macOS", "a Mac"
		if runtime.GOOS == "windows" {
			system, machine = "Windows", "Windows"
		}
		output, err := host.run(host.binary, append([]string{"try"}, args...)...)
		Expect(err).To(HaveOccurred())
		Expect(output).To(BeEmpty())
		message := strings.ReplaceAll(err.Error(), "\r\n", "\n")
		Expect(message).To(ContainSubstring("result: exit status 1\n"))
		Expect(strings.Count(message, "devex try can't run on "+system+". It uses a Linux container, which can't show how this configuration works on "+machine+".\nNothing was installed or changed.\nTo see what would change on this computer: devex setup --dry-run\n")).To(Equal(1), message)
	},
	Entry("for the whole setup"),
	Entry("for one application", "ripgrep"),
	Entry("in a dry run", "--dry-run"),
)
