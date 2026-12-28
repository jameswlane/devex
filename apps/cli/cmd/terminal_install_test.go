package main

import (
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/tui"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Windows deferred installs", func() {
	It("signals a partial run and preserves ordinary failures", func() {
		Expect(exitCode(errors.Join(tui.ErrPendingInstalls, nil))).To(Equal(3))
		Expect(exitCode(errors.New("failure"))).To(Equal(1))
	})
})
