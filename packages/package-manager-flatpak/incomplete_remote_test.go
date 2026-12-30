package main

import (
	"context"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Flatpak 1.14 refuses a key after it has added the remote.
var _ = Describe("A new remote whose key flatpak refuses", func() {
	var recorder *sdktest.Recorder
	add := func() error {
		return addVerifiedRemote(context.Background(), userInstallation, "example", "https://example.com/example.flatpakrepo", "/key.gpg")
	}
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-add", "--user", "--disable", "--gpg-import=/key.gpg", "example", "https://example.com/example.flatpakrepo"}, sdktest.Response{ExitCode: 1})
		recorder.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "example\thttps://example.com/repo/\tuser,disabled,no-gpg-verify\n"})
	})
	It("is removed again", func() {
		Expect(add()).To(HaveOccurred())
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: []string{"remote-delete", "--user", "example"}}))
	})
	It("is named when it can't be removed", func() {
		recorder.Script("flatpak", []string{"remote-delete", "--user", "example"}, sdktest.Response{ExitCode: 1})
		Expect(add()).To(MatchError(ContainSubstring("the incomplete remote example could not be removed")))
	})
})
