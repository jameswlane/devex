package help

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Help rendering", func() {
	It("keeps buffer output plain without probing the terminal, including after resizing", func() {
		var out bytes.Buffer
		Expect(isTerminalWriter(&out)).To(BeFalse())
		manager, err := NewHelpManager(&out)
		Expect(err).NotTo(HaveOccurred())

		checkPlain := func() {
			content, err := manager.RenderTopic("overview")
			Expect(err).NotTo(HaveOccurred())
			Expect(content).To(ContainSubstring("DevEx"))
			Expect(content).NotTo(ContainSubstring("\x1b"))
		}
		checkPlain()
		manager.SetWidth(50)
		checkPlain()
	})
})
