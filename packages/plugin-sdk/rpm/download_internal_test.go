package rpm

import (
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("RPM downloads without Content-Length", func() {
	It("allows the limit and stops reading after one excess byte", func() {
		Expect(copyDownload(io.Discard, strings.NewReader("1234"), 4)).To(Succeed())
		body := strings.NewReader("123456")
		Expect(copyDownload(io.Discard, body, 4)).To(MatchError(errTooLarge))
		Expect(body.Len()).To(Equal(1))
	})
})
