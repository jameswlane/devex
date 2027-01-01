package sdk_test

import (
	"context"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Package queries", func() {
	ask := func(lines []string, err error) (sdk.Response, error) {
		provider := sdk.NewProvider[sdk.PackagesItem, map[string]any](sdk.PluginInfo{Name: "demo"})
		provider.HandlePackageQuery(sdk.CommandRepositoryStatus, "Check", func(context.Context, string) ([]string, error) {
			return lines, err
		})
		return sdktest.RunProvider(context.Background(), provider, sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
	}

	It("answers with a JSON array, also when there is nothing to report", func() {
		resp, err := ask(nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(HaveField("Status", sdk.StatusPlanned), HaveField("Data", MatchJSON(`[]`)))))
	})

	It("keeps what a query found before it failed", func() {
		resp, err := ask([]string{"from a PPA"}, errors.New("apt broken"))
		Expect(err).To(MatchError(ContainSubstring("git: apt broken")))
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", "apt broken"),
			HaveField("Data", MatchJSON(`["from a PPA"]`)),
		)))
	})

	It("fails without data when a query found nothing", func() {
		resp, err := ask(nil, errors.New("apt broken"))
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(HaveField("Status", sdk.StatusFailed), HaveField("Data", BeEmpty()))))
	})

	It("names the failed command, its exit status and its reason on one line", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "tool")
		recorder.Script("tool", []string{"info", "git"}, sdktest.Response{ExitCode: 104, Stdout: "partial\n", Stderr: "first\n  second\n"})
		stdout, stderr, err := sdk.RunQuery(context.Background(), "tool", "info", "git")
		Expect(err).To(MatchError("tool info git: exit status 104: first second"))
		Expect(sdk.ExitStatus(err)).To(Equal(104))
		Expect(stdout).To(Equal("partial\n"))
		Expect(stderr).To(Equal("first\n  second\n"))

		recorder.Script("tool", []string{"info", "git"}, sdktest.Response{ExitCode: 1, Stdout: "package git is not installed\n"})
		_, _, err = sdk.RunQuery(context.Background(), "tool", "info", "git")
		Expect(err).To(MatchError("tool info git: exit status 1: package git is not installed"))
	})

	It("returns the cancellation, not the killed command", func() {
		sdktest.NewRecorder(GinkgoT(), "tool")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := sdk.RunQuery(ctx, "tool")
		Expect(err).To(Equal(context.Canceled))
	})
})
