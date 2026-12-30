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

	// Flatpak imports a key without turning verification on, so the remote stays
	// disabled until it does. The option replaces a key in the .flatpakrepo file.
	addNew := func(scope string) []string {
		return []string{"remote-add", "--" + scope, "--disable", "--gpg-import=" + key, exampleRemote, exampleURL}
	}
	enable := func(scope string) []string {
		return []string{"remote-modify", "--" + scope, "--enable", "--gpg-verify", exampleRemote}
	}
	It("enables a new remote only with signature verification", func() {
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(changes(recorder)).To(Equal([]sdktest.Call{
			{Args: addNew("system"), ElevationRequested: true},
			{Args: enable("system"), ElevationRequested: true},
		}))
	})

	It("finds a key named relative to the current directory", func() {
		dir, err := filepath.EvalSymlinks(filepath.Dir(key))
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Chdir(dir)
		key = filepath.Join(dir, "key.gpg")
		_, err = add("key.gpg", sdk.RequestOptions{Scope: "user"})
		Expect(err).NotTo(HaveOccurred())
		Expect(changes(recorder)).To(Equal([]sdktest.Call{{Args: addNew("user")}, {Args: enable("user")}}))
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

	DescribeTable("fails when a new remote gets no verification", func(step func(string) []string) {
		recorder.Script("flatpak", step("system"), sdktest.Response{ExitCode: 1})
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).To(MatchError(ContainSubstring("failed to add remote example")))
		Expect(changes(recorder)).NotTo(ContainElement(HaveField("Args", ContainElement("remote-delete"))))
	}, Entry("refused key", addNew), Entry("not enabled", enable))

	// Flatpak 1.14 turns verification on before it reads the key.
	DescribeTable("leaves a remote that exists as it was when flatpak refuses the key", func(options string, restore ...sdktest.Call) {
		scriptRemotes(recorder, "system", "example\t"+exampleRepository+"\t"+options+"\n")
		recorder.Script("flatpak", verify("system"), sdktest.Response{ExitCode: 1})
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).To(MatchError(ContainSubstring("failed to import the GPG key for remote example")))
		Expect(changes(recorder)).To(Equal(append([]sdktest.Call{{Args: verify("system"), ElevationRequested: true}}, restore...)))
	},
		Entry("without verification", "system,no-gpg-verify", sdktest.Call{Args: []string{"remote-modify", "--system", "--no-gpg-verify", exampleRemote}, ElevationRequested: true}),
		Entry("with verification", "system"),
	)

	It("says so when that remote can't be put back", func() {
		scriptRemotes(recorder, "system", "example\t"+exampleRepository+"\tsystem,no-gpg-verify\n")
		recorder.Script("flatpak", verify("system"), sdktest.Response{ExitCode: 1})
		recorder.Script("flatpak", []string{"remote-modify", "--system", "--no-gpg-verify", exampleRemote}, sdktest.Response{ExitCode: 1})
		_, err := add(key, sdk.RequestOptions{})
		Expect(err).To(MatchError(ContainSubstring("could not be put back")))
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
