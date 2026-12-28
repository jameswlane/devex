//go:build !unix

package sdk

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Non-Unix storage ownership", func() {
	It("refuses Unix directory ownership checks with an unsupported error", func() {
		Expect(checkDirectoryOwner(nil, 1000)).To(MatchError(errors.ErrUnsupported))
	})
})
