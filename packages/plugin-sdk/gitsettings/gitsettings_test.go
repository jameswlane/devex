package gitsettings_test

import (
	"regexp"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
)

var _ = Describe("gitsettings", func() {
	DescribeTable("CheckKey", func(key string, wantErr string) {
		err := gitsettings.CheckKey(key)
		if wantErr == "" {
			Expect(err).NotTo(HaveOccurred())
		} else {
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
			Expect(err.Error()).To(ContainSubstring(strconv.Quote(key)))
		}
	},
		Entry("simple key", "pull.rebase", ""),
		Entry("mixed-case key", "init.defaultBranch", ""),
		Entry("digit-leading section with hyphen", "2fa-check.enabled", ""),
		Entry("hyphenated section and key", "send-email.smtp-server", ""),
		Entry("subsection with dots and colon", "url.git@github.com:.insteadOf", ""),
		Entry("subsection with URL path", "credential.https://example.com/repo.helper", ""),
		Entry("user.signingKey is allowed", "user.signingKey", ""),
		Entry("user with subsection and name is allowed", "user.work.name", ""),
		Entry("missing dot", "pull", "section[.subsection].key"),
		Entry("empty key", "", "section[.subsection].key"),
		Entry("leading dot", ".pull.rebase", "section[.subsection].key"),
		Entry("trailing dot", "pull.rebase.", "section[.subsection].key"),
		Entry("empty subsection", "pull..rebase", "section[.subsection].key"),
		Entry("hyphen-leading section", "-pull.rebase", "section[.subsection].key"),
		Entry("digit-leading variable name", "pull.1rebase", "section[.subsection].key"),
		Entry("underscore in section", "pull_cfg.rebase", "section[.subsection].key"),
		Entry("underscore in variable name", "pull.fast_forward", "section[.subsection].key"),
		Entry("space in section", "my pull.rebase", "section[.subsection].key"),
		Entry("control char in subsection", "url.bad\nline.insteadOf", "section[.subsection].key"),
		Entry("tab in subsection", "url.bad\tname.insteadOf", "section[.subsection].key"),
		Entry("DEL in subsection", "url.bad\x7fname.insteadOf", "section[.subsection].key"),
		Entry("C1 control in subsection", "url.bad\u0085name.insteadOf", "section[.subsection].key"),
		Entry("rejects user.name", "user.name", "top-level name"),
		Entry("rejects USER.NAME case-insensitively", "USER.NAME", "top-level name"),
		Entry("rejects user.email", "user.email", "top-level email"),
		Entry("rejects User.Email case-insensitively", "User.Email", "top-level email"),
		Entry("rejects alias.*", "alias.st", "use aliases"),
		Entry("rejects Alias.* case-insensitively", "Alias.CO", "use aliases"),
		Entry("rejects alias with subsection", "alias.sub.cmd", "use aliases"),
	)

	DescribeTable("CheckValue", func(value string, wantErr string) {
		err := gitsettings.CheckValue("core.pager", value)
		if wantErr == "" {
			Expect(err).NotTo(HaveOccurred())
		} else {
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
			Expect(err.Error()).To(ContainSubstring("core.pager"))
			if value != "" {
				Expect(err.Error()).NotTo(ContainSubstring(value))
			}
		}
	},
		Entry("simple string", "main", ""),
		Entry("command with flags", "less -FRX", ""),
		Entry("bang credential helper", "!gh auth git-credential", ""),
		Entry("shell metacharacters allowed", "!f() { echo $1 | cat; }; f", ""),
		Entry("tab is allowed", "col1\tcol2", ""),
		Entry("empty value", "", "cannot be empty"),
		Entry("newline rejected", "secret-token\nline2", "control characters"),
		Entry("carriage return rejected", "secret-token\r", "control characters"),
		Entry("NUL rejected", "secret\x00token", "control characters"),
		Entry("ESC rejected", "secret\x1b[31m", "control characters"),
		Entry("DEL rejected", "secret\x7f", "control characters"),
		Entry("C1 control rejected", "secret\u0085", "control characters"),
		Entry("invalid UTF-8 rejected", "secret\xff", "valid UTF-8"),
	)

	It("accepts distinct subsection case and rejects case-insensitive duplicates in sorted order", func() {
		Expect(gitsettings.Check(map[string]string{
			"url.A.insteadOf": "https://a.example/",
			"url.a.insteadOf": "https://b.example/",
		})).To(Succeed())

		err := gitsettings.Check(map[string]string{
			"z.bad_key":   "secret\nvalue",
			"Pull.Rebase": "true",
			"pull.rebase": "false",
			"alias.co":    "checkout",
		})
		Expect(err).To(HaveOccurred())
		msg := err.Error()
		Expect(msg).NotTo(ContainSubstring("secret"))
		idxAlias := strings.Index(msg, `"alias.co"`)
		idxDup := strings.Index(msg, `"pull.rebase" duplicates "Pull.Rebase"`)
		idxBadKey := strings.Index(msg, `"z.bad_key"`)
		idxBadVal := strings.Index(msg, `"z.bad_key" value cannot contain control characters`)
		Expect(idxAlias).To(BeNumerically(">=", 0))
		Expect(idxDup).To(BeNumerically(">", idxAlias))
		Expect(idxBadKey).To(BeNumerically(">", idxDup))
		Expect(idxBadVal).To(BeNumerically(">", idxBadKey))
	})

	It("exposes a KeyPattern compatible with Go regexp and struct tags", func() {
		Expect(gitsettings.KeyPattern).NotTo(ContainSubstring(","))
		re, err := regexp.Compile(gitsettings.KeyPattern)
		Expect(err).NotTo(HaveOccurred())
		Expect(re.MatchString("pull.rebase")).To(BeTrue())
		Expect(re.MatchString("url.git@github.com:.insteadOf")).To(BeTrue())
		Expect(re.MatchString("pull")).To(BeFalse())
		Expect(re.MatchString("pull..rebase")).To(BeFalse())
		Expect(re.MatchString("pull.1bad")).To(BeFalse())
		Expect(re.MatchString("-pull.rebase")).To(BeFalse())
		Expect(re.MatchString("url.bad\nline.insteadOf")).To(BeFalse())
	})
})
