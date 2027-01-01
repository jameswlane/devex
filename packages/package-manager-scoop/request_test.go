package main

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Scoop validation and parsing", func() {
	DescribeTable("rejects unsafe or unsupported package references",
		func(ref, want string) {
			_, err := parsePackageRef(ref)
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("empty", "", "invalid Scoop package identifier"),
		Entry("option flag", "--global", "unsupported Scoop option"),
		Entry("leading dot", ".hidden", "invalid Scoop package identifier"),
		Entry("trailing dot", "jq.", "invalid Scoop package identifier"),
		Entry("dotdot", "a..b", "invalid Scoop package identifier"),
		Entry("version pin", "jq@1.7.1", "@version pins are not supported"),
		Entry("https manifest url", "https://example.com/jq.json", "URLs and file paths"),
		Entry("windows path", `C:\tools\jq.json`, "URLs and file paths"),
		Entry("relative manifest", "bucket/app.json", "manifest files are not supported"),
		Entry("too many segments", "a/b/c", "invalid Scoop package identifier"),
		Entry("wildcard", "*", "invalid Scoop package identifier"),
		Entry("cmd metachar", "jq&calc", "invalid Scoop package identifier"),
		Entry("scoop bare", "scoop", "managing Scoop itself"),
		Entry("scoop mixed case", "main/ScOoP", "managing Scoop itself"),
		Entry("overlong segment", strings.Repeat("a", 65), "invalid Scoop package identifier"),
	)

	DescribeTable("accepts valid package references and defaults install bucket to main",
		func(raw, bucket, app, installTarget string) {
			ref, err := parsePackageRef(raw)
			Expect(err).NotTo(HaveOccurred())
			Expect(ref).To(Equal(packageRef{raw: raw, bucket: bucket, app: app}))
			Expect(ref.installTarget()).To(Equal(installTarget))
		},
		Entry("plain app", "jq", "", "jq", "main/jq"),
		Entry("bucket qualified", "extras/lazygit", "extras", "lazygit", "extras/lazygit"),
		Entry("digits hyphens dots underscores", "nerd-fonts/JetBrains_Mono.NF", "nerd-fonts", "JetBrains_Mono.NF", "nerd-fonts/JetBrains_Mono.NF"),
	)

	DescribeTable("validates declared buckets and resolves known URLs",
		func(buckets []ScoopBucket, wantURLs []string, errSubstr string) {
			got, err := parseBuckets(buckets)
			if errSubstr != "" {
				Expect(err).To(MatchError(ContainSubstring(errSubstr)))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			urls := make([]string, 0, len(got))
			for _, b := range got {
				urls = append(urls, b.url)
			}
			Expect(urls).To(Equal(wantURLs))
		},
		Entry("all known buckets resolve without url",
			[]ScoopBucket{{Name: "main"}, {Name: "extras"}, {Name: "nerd-fonts"}},
			[]string{
				"https://github.com/ScoopInstaller/Main",
				"https://github.com/ScoopInstaller/Extras",
				"https://github.com/matthewjberger/scoop-nerd-fonts",
			}, ""),
		Entry("deduplicates equal bucket urls case-insensitively",
			[]ScoopBucket{
				{Name: "extras"},
				{Name: "EXTRAS", URL: "https://github.com/scoopinstaller/extras.git"},
			},
			[]string{"https://github.com/ScoopInstaller/Extras"}, ""),
		Entry("rejects duplicate bucket names with different urls",
			[]ScoopBucket{
				{Name: "extras"},
				{Name: "Extras", URL: "https://example.com/fork/extras"},
			}, nil, "conflicting URLs"),
		Entry("requires url for unknown bucket",
			[]ScoopBucket{{Name: "custom"}}, nil, "requires an explicit https:// url"),
		Entry("rejects http url",
			[]ScoopBucket{{Name: "custom", URL: "http://example.com/bucket"}}, nil, "must use https://"),
		Entry("rejects userinfo in url",
			[]ScoopBucket{{Name: "custom", URL: "https://user:pass@example.com/bucket"}}, nil, "disallowed characters"),
		Entry("rejects query string in url",
			[]ScoopBucket{{Name: "custom", URL: "https://example.com/bucket?x=1"}}, nil, "query parameters or fragments"),
		Entry("rejects fragment in url",
			[]ScoopBucket{{Name: "custom", URL: "https://example.com/bucket#main"}}, nil, "query parameters or fragments"),
		Entry("rejects cmd metacharacters in url",
			[]ScoopBucket{{Name: "custom", URL: "https://example.com/bucket&calc"}}, nil, "disallowed characters"),
		Entry("rejects missing repo path",
			[]ScoopBucket{{Name: "custom", URL: "https://example.com/"}}, nil, "repository path"),
	)

	DescribeTable("does not repeat credentials from a refused bucket URL",
		func(raw string) {
			_, err := parseBuckets([]ScoopBucket{{Name: "custom", URL: raw}})
			Expect(err).To(MatchError(And(ContainSubstring("[redacted]"), Not(ContainSubstring("hunter2")))))
		},
		Entry("user info", "https://bot:hunter2@example.com/bucket"),
		Entry("user info with an at sign", "https://bot:p@hunter2@example.com/bucket"),
		Entry("token in the query", "https://example.com/bucket?token=hunter2"),
		Entry("fragment", "https://example.com/bucket#hunter2"),
		Entry("unparsable URL", "https://bot:hunter2@exa%zzmple.com/bucket"),
	)

	Describe("export JSON parsing and output matching", func() {
		It("tolerates UTF-8 BOM and leading warning lines in scoop export", func() {
			raw := "\uFEFFWARN Some warning line\nAnother notice\n{\n  \"buckets\": [{\"Name\": \"main\", \"Source\": \"https://github.com/ScoopInstaller/Main\"}],\n  \"apps\": [{\"Name\": \"jq\", \"Version\": \"1.7.1\", \"Source\": \"main\", \"Info\": \"64bit\"}]\n}\n"
			exp, err := parseExport(raw)
			Expect(err).NotTo(HaveOccurred())
			Expect(exp.Buckets).To(HaveLen(1))
			Expect(exp.Apps).To(HaveLen(1))
			Expect(exp.Apps[0].Name).To(Equal("jq"))
		})

		It("handles single-object buckets/apps from PowerShell ConvertTo-Json", func() {
			raw := `{"buckets":{"Name":"extras","Source":"https://github.com/ScoopInstaller/Extras"},"apps":{"Name":"ripgrep","Version":"14.1.0","Source":"main","Info":""}}`
			exp, err := parseExport(raw)
			Expect(err).NotTo(HaveOccurred())
			Expect(exp.Buckets).To(HaveLen(1))
			Expect(exp.Apps).To(HaveLen(1))
		})

		DescribeTable("rejects unparsable export output instead of reporting absence",
			func(raw string) {
				_, err := parseExport(raw)
				Expect(err).To(HaveOccurred())
			},
			Entry("empty output", ""),
			Entry("plain error text", "ERROR: failed to read apps"),
			Entry("corrupt json", `{"buckets":[`),
			Entry("missing both keys", `{"other": 1}`),
			Entry("missing apps", `{"buckets":[]}`),
			Entry("missing buckets", `{"apps":[]}`),
			Entry("trailing garbage", `{"buckets":[],"apps":[]} trailing`),
		)

		DescribeTable("matches Scoop affirmative no-op upgrade lines only for the exact app and version",
			func(stdout, app, ver string, want bool) {
				Expect(isUpgradeAlreadyLatest(teeOutput{stdout: stdout}, app, ver)).To(Equal(want))
			},
			Entry("status latest line", "\x1b[32mjq: 1.7.1 (latest version)\x1b[0m\n", "jq", "1.7.1", true),
			Entry("warn already installed line", "WARN  The latest version of 'neovim-nightly' (nightly-20270101) is already installed.\n", "neovim-nightly", "nightly-20270101", true),
			Entry("case-insensitive app name", "JQ: 1.7.1 (latest version)\n", "jq", "1.7.1", true),
			Entry("different app name", "other: 1.7.1 (latest version)\n", "jq", "1.7.1", false),
			Entry("different version", "jq: 1.8.0 (latest version)\n", "jq", "1.7.1", false),
			Entry("empty output", "", "jq", "1.7.1", false),
			Entry("generic banner only", "Latest versions for all apps are installed!\n", "jq", "1.7.1", false),
		)
	})

	Describe("schema annotations", func() {
		It("marks buckets.url as source=url and install/ensure-installed/update/upgrade as described sources", func() {
			plugin := NewScoopPlugin()
			schema := plugin.Schema()
			props := schema["properties"].(map[string]any)

			itemSchema := props["item"].(map[string]any)
			Expect(itemSchema[sdk.AnnotationDescribedSources]).To(ConsistOf(
				sdk.CommandInstall,
				sdk.CommandEnsureInstalled,
				"update",
				sdk.CommandUpgrade,
			))

			settingsSchema := props["settings"].(map[string]any)
			settingsProps := settingsSchema["properties"].(map[string]any)
			bucketsProp := settingsProps["buckets"].(map[string]any)
			bucketItem := bucketsProp["items"].(map[string]any)
			bucketProps := bucketItem["properties"].(map[string]any)
			urlProp := bucketProps["url"].(map[string]any)
			Expect(urlProp[sdk.AnnotationSource]).To(Equal("url"))
		})
	})
})
