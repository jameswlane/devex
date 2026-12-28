package types_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Package scope flags", Serial, func() {
	DescribeTable("pass on only a scope the provider lists", func(choices, want []string) {
		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{
			Name: "scoped", CatalogKnown: true,
			Catalog: sdk.CatalogPolicy{ScopeOption: "--scope", Values: []string{"--scope"}, Choices: map[string][]string{"--scope": choices}},
		}))
		opt := types.InstallOption{Provider: "scoped", Scope: "system", Config: map[string]any{"packages": []string{"Example.App"}}}

		resolved, err := opt.ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved.Packages).To(Equal([]string{"Example.App"}))
		Expect(resolved.Options).To(Equal(want))
	},
		Entry("when the metadata lists it", []string{"user", "machine", "system"}, []string{"--scope=system"}),
		Entry("when older metadata does not", []string{"user", "machine"}, []string(nil)),
	)
})
