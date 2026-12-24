package redact_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/redact"
)

var _ = Describe("Values", func() {
	DescribeTable("redacts overlapping sensitive values from strings",
		func(text string, values []string, expected string) {
			Expect(redact.Values(text, values)).To(Equal(expected))
		},
		Entry("overlapping answers of equal length", "abcdefgh", []string{"abcdef", "cdefgh"}, "[REDACTED]"),
		Entry("overlapping answers of equal length in reversed order", "abcdefgh", []string{"cdefgh", "abcdef"}, "[REDACTED]"),
		Entry("overlapping answers of different lengths with shorter first", "abcdefgh", []string{"abc", "bcdefgh"}, "[REDACTED]"),
		Entry("overlapping answers of different lengths with shorter last", "abcdefgh", []string{"abcdefg", "fgh"}, "[REDACTED]"),
		Entry("keeps surrounding text around overlapping answers", "prefix abcdefgh suffix", []string{"abcdef", "cdefgh"}, "prefix [REDACTED] suffix"),
		Entry("value nested in a longer one", "4821", []string{"1", "4821"}, "[REDACTED]"),
		Entry("value nested at the start of a longer one", "4821", []string{"48", "4821"}, "[REDACTED]"),
		Entry("self-overlapping value", "ababa", []string{"aba"}, "[REDACTED]"),
		Entry("touching matches stay separate", "abab", []string{"ab"}, "[REDACTED][REDACTED]"),
		Entry("no match returns text unchanged", "nothing secret here", []string{"abcdef", "cdefgh"}, "nothing secret here"),
		Entry("empty values are skipped", "hello secret", []string{"", "secret", ""}, "hello [REDACTED]"),
		Entry("only empty values leaves text unchanged", "hello", []string{""}, "hello"),
	)
})
