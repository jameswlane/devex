package main

import (
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/vcshosttest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMain(m *testing.M) { vcshosttest.Main(m, newPlugin) }

func TestHost(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "tool-gitlab Suite")
}

var _ = Describe("vcs-host gitlab", func() {
	vcshosttest.Specs(newPlugin, "glab", "gitlab.com")

	DescribeTable("refuses a host it isn't set up for, and accepts its own",
		func(ctx SpecContext, command string) {
			// devex plugin run turns each word after the command into an item.
			request := func(host string) sdk.Request {
				req, err := sdk.RequestFromArgs(command, []string{"--dry-run", host})
				Expect(err).NotTo(HaveOccurred())
				return req
			}
			_, err := sdktest.RunProvider(ctx, newPlugin(), request("github.com"))
			Expect(err).To(MatchError(ContainSubstring(command + " acts on configured hosts; choose hosts with the hosts setting")))

			resp, err := sdktest.RunProvider(ctx, newPlugin(), request("gitlab.com"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("gitlab.com"))
		},
		Entry(nil, "auth"),
		Entry(nil, "auth-status"),
		Entry(nil, "setup-git"),
	)
})
