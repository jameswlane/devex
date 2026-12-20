package sdk_test

import (
	"context"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Catalog metadata", func() {
	It("reads only declared policy and rejects malformed embedded declarations", func() {
		Expect(sdk.CatalogFromMetadata([]byte("name: other"))).To(BeNil())
		policy := sdk.CatalogFromMetadata([]byte("name: other\ncatalog:\n  script_download: true\n  maintenance: [upgrade]"))
		Expect(policy).To(Equal(&sdk.CatalogPolicy{ScriptDownload: true, Maintenance: []string{"upgrade"}}))
		Expect(func() { sdk.CatalogFromMetadata([]byte("catalog: invalid")) }).To(Panic())
	})
})

var _ = Describe("Single-package query protocol", func() {
	It("distinguishes empty findings from failed, cancelled and ambiguous queries", func() {
		plugin := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "package-manager-other"})
		var calls []string
		var failure error
		plugin.HandlePackageQuery(sdk.CommandDependents, "Find dependents", func(_ context.Context, name string) ([]string, error) {
			calls = append(calls, name)
			return nil, failure
		})
		item := sdk.PackagesItem{ID: "package", Packages: []string{"package"}}
		request := sdktest.NewRequest(sdk.CommandDependents).Item(item).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, request)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("package")
		Expect(ok).To(BeTrue())
		Expect(result.Data).To(MatchJSON("[]"))
		failure = errors.New("query failed")
		_, err = sdktest.RunProvider(context.Background(), plugin, request)
		Expect(err).To(MatchError(ContainSubstring("query failed")))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = sdktest.RunProvider(ctx, plugin, request)
		Expect(err).To(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandDependents).Item(item).Item(item).Build())
		Expect(err).To(HaveOccurred())
		Expect(calls).To(Equal([]string{"package", "package"}))
	})
})
