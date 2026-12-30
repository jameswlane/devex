package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// secondCopy stands in for the plugin's second copy, which runs as the user.
type secondCopy struct{ homes []string }

func (s *secondCopy) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Name == "true" {
		return nil // the check of the working directory
	}
	s.homes = append(s.homes, plan.IntendedUser.HomeDir)
	return sdktest.Respond(plan, sdk.Event{Type: sdk.EventResult, Item: "six", Status: sdk.StatusInstalled})
}

func installRequest(item PipItem) sdk.Request {
	item.PackagesItem = sdk.PackagesItem{ID: "six"}
	return sdktest.NewRequest(sdk.CommandInstall).Item(item).Build()
}

var _ = Describe("The Python that mise manages (#1569)", func() {
	var recorder *sdktest.Recorder

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "mise's shims are links")
		for _, name := range []string{"MISE_SHIMS_DIR", "MISE_DATA_DIR", "XDG_DATA_HOME", "VIRTUAL_ENV", "CONDA_DEFAULT_ENV", "CI", "DEVEX_UNATTENDED"} {
			GinkgoT().Setenv(name, "")
		}
	})

	run := func(req sdk.Request) error {
		_, err := sdktest.RunProvider(context.Background(), NewPipPlugin(), req)
		return err
	}
	// Turns the folder of the recorded tools into mise's shims, which are not on
	// PATH, and returns it.
	onlyInShims := func(tool string) string {
		path, err := exec.LookPath(tool)
		Expect(err).NotTo(HaveOccurred())
		shims := filepath.Dir(path)
		GinkgoT().Setenv("MISE_SHIMS_DIR", shims)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		return shims
	}

	Context("without sudo", func() {
		var home string

		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "pip", "python3")
			home = GinkgoT().TempDir()
			testhost.SetHome(GinkgoT(), home)
		})

		It("runs a pip that only mise's shims have, without sudo", func() {
			shims := onlyInShims("pip")
			before := os.Getenv("PATH")
			Expect(run(installRequest(PipItem{}))).To(Succeed())
			Expect(recorder.Calls("pip")).To(ContainElement(sdktest.Call{Args: []string{"install", "six"}}))
			Expect(os.Getenv("PATH")).To(HavePrefix(before + string(os.PathListSeparator) + shims))
		})

		It("keeps the pip on PATH when mise has one too", func() {
			before := os.Getenv("PATH")
			shims := filepath.Join(home, ".local", "share", "mise", "shims")
			Expect(os.MkdirAll(shims, 0o750)).To(Succeed())
			program, err := os.Executable()
			Expect(err).NotTo(HaveOccurred())
			testhost.Symlink(GinkgoT(), program, filepath.Join(shims, "pip"))
			Expect(run(installRequest(PipItem{}))).To(Succeed())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{{Args: []string{"install", "six"}, ElevationRequested: true}}))
			Expect(os.Getenv("PATH")).To(Equal(before))
		})

		It("reports that there is no pip at all", func() {
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			Expect(run(installRequest(PipItem{}))).To(MatchError(ContainSubstring("pip is not available on this system")))
		})

		It("creates a virtual environment with a Python that only the shims have, without sudo", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			onlyInShims("python3")
			Expect(run(sdktest.NewRequest("create-venv").Build())).To(Succeed())
			Expect(recorder.Calls("python3")).To(ContainElement(sdktest.Call{Args: []string{"-m", "venv", "venv"}}))
		})

		It("installs into the active virtual environment, which sudo would leave", func() {
			GinkgoT().Setenv("VIRTUAL_ENV", home)
			Expect(run(installRequest(PipItem{}))).To(Succeed())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{{Args: []string{"install", "six"}}}))
			desc, err := sdktest.DescribeProvider(context.Background(), NewPipPlugin(), installRequest(PipItem{}))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
		})
	})

	Context("under sudo", func() {
		var second *secondCopy
		var userHome string

		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "pip")
			second = &secondCopy{}
			_, userHome = sdktest.UnderSudo(GinkgoT(), second)
		})

		It("runs a pip that only the user's mise has as that user", func() {
			onlyInShims("pip")
			Expect(run(installRequest(PipItem{}))).To(Succeed())
			Expect(second.homes).To(Equal([]string{userHome}))
			Expect(recorder.Calls("pip")).To(BeEmpty())
		})

		It("never runs the user's Python as root for a system-wide request", func() {
			onlyInShims("pip")
			req := installRequest(PipItem{})
			req.Options.Scope = "system"
			Expect(run(req)).To(MatchError(ContainSubstring("pip is not available on this system")))
			Expect(recorder.Calls("pip")).To(BeEmpty())
		})

		It("installs a user package for the user, not for root", func() {
			Expect(run(installRequest(PipItem{User: true}))).To(Succeed())
			Expect(second.homes).To(Equal([]string{userHome}))
			Expect(recorder.Calls("pip")).To(BeEmpty())
		})

		It("keeps the pip on PATH for a system package", func() {
			Expect(run(installRequest(PipItem{}))).To(Succeed())
			Expect(second.homes).To(BeEmpty())
			Expect(recorder.Calls("pip")).To(HaveLen(1))
		})
	})
})
