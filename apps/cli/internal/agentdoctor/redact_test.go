package agentdoctor_test

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/agentdoctor"
)

var _ = Describe("Output redaction", func() {
	It("redacts overlapping secrets in table and JSON output while leaving secrets shorter than 6 bytes alone", func() {
		report := agentdoctor.Report{
			Problems: []agentdoctor.Problem{
				{
					Code:    "example",
					Agent:   "claude",
					Summary: "got abcdefg7hi here with short",
					Fix:     "fix abcdefg7hi and short",
				},
			},
		}
		secrets := []string{"abcdefg7", "cdefg7hi", "short"}

		table := agentdoctor.FormatTable(report, secrets)
		Expect(table).To(ContainSubstring("got [REDACTED] here with short"))
		Expect(table).To(ContainSubstring("fix [REDACTED] and short"))
		Expect(table).NotTo(ContainSubstring("abcdefg7"))
		Expect(table).NotTo(ContainSubstring("cdefg7hi"))

		jsonBytes, err := agentdoctor.FormatJSON(report, secrets)
		Expect(err).NotTo(HaveOccurred())
		var decoded agentdoctor.Report
		Expect(json.Unmarshal(jsonBytes, &decoded)).To(Succeed())
		Expect(decoded.Problems).To(HaveLen(1))
		Expect(decoded.Problems[0].Summary).To(Equal("got [REDACTED] here with short"))
		Expect(decoded.Problems[0].Fix).To(Equal("fix [REDACTED] and short"))
	})
})
