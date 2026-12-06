package main_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	main "github.com/jameswlane/devex/packages/tool-git"
)

var _ = Describe("Git Config", func() {
	var (
		plugin   *main.GitPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		plugin = main.NewGitPlugin()
		recorder = sdktest.NewRecorder(GinkgoT(), "git")
	})

	Describe("config request settings", func() {
		It("configures user name and email from structured settings", func() {
			req := sdktest.NewRequest("config").
				Settings(main.GitSettings{Name: "John Doe", Email: "john@example.com"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("git")).To(Equal([]sdktest.Call{
				{Args: []string{"config", "--global", "user.name", "John Doe"}},
				{Args: []string{"config", "--global", "user.email", "john@example.com"}},
			}))
		})

		It("handles apostrophes and unicode characters in names", func() {
			for _, name := range []string{"John O'Connor", "José María"} {
				req := sdktest.NewRequest("config").
					Settings(main.GitSettings{Name: name, Email: "user@test.com"}).
					Build()
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(recorder.Calls("git")).To(ContainElement(sdktest.Call{Args: []string{"config", "--global", "user.name", "John O'Connor"}}))
			Expect(recorder.Calls("git")).To(ContainElement(sdktest.Call{Args: []string{"config", "--global", "user.name", "José María"}}))
		})

		It("returns skipped when no name, email, or defaults are configured", func() {
			recorder.Script("git", []string{"config", "--global", "user.name"}, sdktest.Response{ExitCode: 1})
			recorder.Script("git", []string{"config", "--global", "user.email"}, sdktest.Response{ExitCode: 1})
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("config").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
		})
	})
})
