package redact_test

import (
	"regexp"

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

var _ = Describe("Pattern", func() {
	labelled := regexp.MustCompile(`(?i)(password=)[^\s,;]+`)
	bearer := regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s,;]+`)
	plainURL := regexp.MustCompile(`https://[^\s]+`)

	DescribeTable("replaces pattern matches and widens across overlapping known values",
		func(text string, pattern *regexp.Regexp, replacement string, values []string, expected string) {
			Expect(redact.Pattern(text, pattern, replacement, values)).To(Equal(expected))
		},
		Entry("no known values matches ReplaceAllString",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", nil,
			labelled.ReplaceAllString("login failed: password=abc,defgh", "${1}[REDACTED]"),
		),
		Entry("value running past the match",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"abc,defgh"},
			"login failed: password=[REDACTED]",
		),
		Entry("value starting before the match",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"=abc"},
			"login failed: password[REDACTED],defgh",
		),
		Entry("two values chained past the match",
			"login failed: password=abc,defgh,ijkl", labelled, "${1}[REDACTED]", []string{"bc,def", "efgh,ijkl"},
			"login failed: password=[REDACTED]",
		),
		Entry("one-character value inside the label does not break the label",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"a", "abc,defgh"},
			"login failed: password=[REDACTED]",
		),
		Entry("value elsewhere in the text is left alone",
			"secret=other login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"other", "abc,defgh"},
			"secret=other login failed: password=[REDACTED]",
		),
		Entry("two matches in one text",
			"password=abc,def and password=ghi;jkl", labelled, "${1}[REDACTED]", []string{"abc,def", "ghi;jkl"},
			"password=[REDACTED] and password=[REDACTED]",
		),
		Entry("pattern without a capture group",
			"GET https://example.org/a tail", plainURL, "[REDACTED_URL]", []string{"/a tail"},
			"GET [REDACTED_URL]",
		),
		Entry("pattern with capture group replaced as a whole when replacement omits ${1}",
			"Bearer abc,defgh", bearer, "[REDACTED_AUTH]", []string{"abc,defgh"},
			"[REDACTED_AUTH]",
		),
		Entry("pattern with capture group and no values matches ReplaceAllString",
			"Bearer bearer-secret", bearer, "[REDACTED_AUTH]", nil,
			bearer.ReplaceAllString("Bearer bearer-secret", "[REDACTED_AUTH]"),
		),
	)
})
