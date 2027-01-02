package installers

import (
	"context"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Time limit of package diagnostics", func() {
	var (
		asked     []string
		responds  bool
		answering sdk.Response
	)
	query := func(ctx context.Context, method string) ([]string, error) {
		return InstalledPackageQuery(ctx, types.AppConfig{InstallMethod: method, Packages: []string{"git"}}, sdk.CommandRepositoryStatus, "git")
	}

	BeforeEach(func() {
		timeout, pause, waits := packageDiagnosticTimeout, packageDiagnosticPause, diagnosticWaits
		DeferCleanup(func() { packageDiagnosticTimeout, packageDiagnosticPause, diagnosticWaits = timeout, pause, waits })
		packageDiagnosticTimeout = 20 * time.Millisecond
		diagnosticWaits = &diagnosticLimiter{until: map[diagnosticQuery]time.Time{}}

		commands := sdk.PluginInfo{Commands: []sdk.PluginCommand{{Name: sdk.CommandRepositoryStatus}, {Name: sdk.CommandSecurityUpdates}}}
		DeferCleanup(SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"zypper": commands, "apt": commands}))
		data, err := json.Marshal([]string{"from another repository"})
		Expect(err).NotTo(HaveOccurred())
		answering = sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusPlanned, Data: data}}}
		asked, responds = nil, false
		DeferCleanup(SetProviderRequestRunnerForTesting(func(ctx context.Context, method string, req sdk.Request) (sdk.Response, error) {
			asked = append(asked, method)
			if responds || method == "apt" || req.Command == sdk.CommandSecurityUpdates {
				return answering, nil
			}
			<-ctx.Done() // as zypper does while a server doesn't answer
			return sdk.Response{}, ctx.Err()
		}))
	})

	It("stops waiting for a package manager that doesn't answer, and says why", func(ctx SpecContext) {
		_, err := query(ctx, "zypper")
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(err).To(MatchError(And(ContainSubstring("zypper took longer than 20ms"), ContainSubstring("not checked"))))
	}, SpecTimeout(10*time.Second))

	It("doesn't wait again for the next app, but still asks other package managers", func(ctx SpecContext) {
		_, err := query(ctx, "zypper")
		Expect(err).To(HaveOccurred())
		_, err = query(ctx, "zypper")
		Expect(err).To(MatchError(ContainSubstring("zypper took longer than")))
		Expect(query(ctx, "apt")).To(Equal([]string{"from another repository"}))
		Expect(asked).To(Equal([]string{"zypper", "apt"}))
	}, SpecTimeout(10*time.Second))

	It("still makes the other query of the same package manager", func(ctx SpecContext) {
		_, err := query(ctx, "zypper")
		Expect(err).To(HaveOccurred())
		app := types.AppConfig{InstallMethod: "zypper", Packages: []string{"git"}}
		Expect(InstalledPackageQuery(ctx, app, sdk.CommandSecurityUpdates, "git")).To(Equal([]string{"from another repository"}))
	}, SpecTimeout(10*time.Second))

	It("asks again after a pause", func(ctx SpecContext) {
		packageDiagnosticPause = 0
		_, err := query(ctx, "zypper")
		Expect(err).To(HaveOccurred())
		responds = true
		Expect(query(ctx, "zypper")).To(Equal([]string{"from another repository"}))
	}, SpecTimeout(10*time.Second))

	It("doesn't blame the package manager when the command is canceled", func(ctx SpecContext) {
		packageDiagnosticTimeout = time.Minute
		canceled, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		_, err := query(canceled, "zypper")
		Expect(err).To(MatchError(context.DeadlineExceeded))
		responds = true
		Expect(query(ctx, "zypper")).NotTo(BeEmpty())
	}, SpecTimeout(10*time.Second))
})
