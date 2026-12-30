package main_test

import (
	"context"
	"os"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Flatpak remote-add with a GPG key (#1550)", func() {
	var (
		recorder *sdktest.Recorder
		key      string
	)
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--user", "--columns=url"}, sdktest.Response{Stdout: exampleRepository + "\n"})
		key = filepath.Join(GinkgoT().TempDir(), "key.gpg")
		Expect(os.WriteFile(key, []byte("key"), 0o600)).To(Succeed())
	})
	add := func(keyFile string, options sdk.RequestOptions) (sdk.Response, error) {
		req := sdktest.NewRequest("remote-add").Settings(map[string]any{"name": exampleRemote, "url": exampleURL, "gpg_import": keyFile}).Build()
		req.Options = options
		return sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), req)
	}
	verify := func(scope string) []string {
		return []string{"remote-modify", "--" + scope, "--gpg-verify", "--gpg-import=" + key, exampleRemote}
	}

	// Real flatpak leaves verification off when only remote-add gets the key.
	It("turns signature verification on for a new remote", func() {
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(changes(recorder)).To(Equal([]sdktest.Call{
			{Args: []string{"remote-add", "--system", exampleRemote, exampleURL}, ElevationRequested: true},
			{Args: verify("system"), ElevationRequested: true},
		}))
	})

	It("finds a key named relative to the current directory", func() {
		dir, err := filepath.EvalSymlinks(filepath.Dir(key))
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Chdir(dir)
		key = filepath.Join(dir, "key.gpg")
		_, err = add("key.gpg", sdk.RequestOptions{Scope: "user"})
		Expect(err).NotTo(HaveOccurred())
		Expect(changes(recorder)).To(ContainElement(sdktest.Call{Args: verify("user")}))
	})

	DescribeTable("adds the key to a remote that exists", func(options string, status sdk.ResultStatus) {
		scriptRemotes(recorder, "system", "example\t"+exampleRepository+"\t"+options+"\n")
		resp, err := add(key, sdk.RequestOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", status)))
		Expect(changes(recorder)).To(Equal([]sdktest.Call{{Args: verify("system"), ElevationRequested: true}}))
	},
		Entry("without verification", "system,no-gpg-verify", sdk.StatusInstalled),
		Entry("with verification", "system", sdk.StatusAlreadyInstalled),
	)

	It("takes the remote back when flatpak refuses the key", func() {
		recorder.Script("flatpak", verify("system"), sdktest.Response{ExitCode: 1})
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).To(MatchError(ContainSubstring("failed to import the GPG key for remote example")))
		Expect(changes(recorder)).To(ContainElement(sdktest.Call{Args: []string{"remote-delete", "--system", exampleRemote}, ElevationRequested: true}))
	})

	It("says so when that remote stays", func() {
		recorder.Script("flatpak", verify("system"), sdktest.Response{ExitCode: 1})
		recorder.Script("flatpak", []string{"remote-delete", "--system", exampleRemote}, sdktest.Response{ExitCode: 1})
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).To(MatchError(ContainSubstring("without signature verification and could not be removed")))
	})

	DescribeTable("fails before it adds anything when there is no key to read", func(options sdk.RequestOptions) {
		Expect(os.WriteFile(key, nil, 0o600)).To(Succeed())
		_, err := add(key, options)
		Expect(err).To(MatchError(ContainSubstring("is empty")))
		_, err = add(key+".missing", options)
		Expect(err).To(MatchError(ContainSubstring("failed to read the GPG key")))
		Expect(recorder.Calls("flatpak")).To(BeEmpty())
	},
		Entry("install", sdk.RequestOptions{}),
		Entry("dry run", sdk.RequestOptions{DryRun: true}),
	)
})

var _ = Describe("Flatpak commands that cover everything", func() {
	named := func(command string) sdk.Request {
		return sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "org.example.App"}).Build()
	}
	DescribeTable("refuse names, which they would ignore", func(command string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		for _, dryRun := range []bool{false, true} {
			req := named(command)
			req.Options.DryRun = dryRun
			_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), req)
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
		}
		Expect(recorder.Calls("flatpak")).To(BeEmpty())
	}, Entry("list", "list"), Entry("add-flathub", "add-flathub"), Entry("remote-list", "remote-list"))

	It("refuses names when describing add-flathub", func() {
		sdktest.NewRecorder(GinkgoT(), "flatpak")
		_, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), named("add-flathub"))
		Expect(err).To(MatchError(ContainSubstring("add-flathub takes no arguments")))
	})
})
