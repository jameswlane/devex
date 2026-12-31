package utils_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("WaitForDockerDaemon on Windows", func() {
	It("never falls back to sudo when docker is unavailable", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "docker")
		rec.Fallback("docker", sdktest.Response{ExitCode: 1, Stderr: "error during connect"})
		rec.Fallback("sudo", sdktest.Response{Stdout: "27.0.0\n"})

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		err := utils.WaitForDockerDaemon(ctx, 500*time.Millisecond)
		Expect(err).To(HaveOccurred())
		Expect(rec.Calls("docker")).NotTo(BeEmpty())
		Expect(rec.Calls("sudo")).To(BeEmpty())
	})
})
