package tui

import (
	"context"
	"os"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Sudo authorization in a terminal (#1442)", func() {
	var recorder *sdktest.Recorder

	BeforeEach(func() {
		user, tty, err := testhelper.OpenTerminal()
		Expect(err).NotTo(HaveOccurred())
		original := os.Stdin
		os.Stdin = tty
		DeferCleanup(func() {
			os.Stdin = original
			Expect(tty.Close()).To(Succeed())
			Expect(user.Close()).To(Succeed())
		})
		recorder = sdktest.NewRecorder(GinkgoT())
	})

	It("doesn't ask a user with passwordless sudo for a password", func() {
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{})
		// What sudo's verifypw=all default does when the user's group entry
		// needs a password.
		recorder.Script("sudo", []string{"-v"}, sdktest.Response{ExitCode: 1, Stderr: "[sudo] password for np: "})

		Expect(authorizeSudo(context.Background(), true)).To(Succeed())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "true"}}}))
	})

	It("asks for the password when sudo needs one", func() {
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-v"}, sdktest.Response{})

		Expect(authorizeSudo(context.Background(), true)).To(Succeed())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "true"}}, {Args: []string{"-v"}}}))
	})
})
