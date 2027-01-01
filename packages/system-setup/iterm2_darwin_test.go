package main

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("iTerm2 settings on a real Mac", func() {
	It("reads them, also when iTerm2 never ran", func() {
		folder, _, err := NewSystemSetupPlugin().iterm2Settings(context.Background(), GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		Expect(folder).NotTo(BeEmpty())
	})
})
