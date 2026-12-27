package main

import (
	"context"
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Schema of the sources an operand names (#1256)", func() {
	It("marks repository, package and key URLs", func() {
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationOperandSources, Equal(map[string]any{
			"install":          "url",
			"ensure-installed": "url",
			"upgrade":          "url",
			"add-repository":   "url",
			"enable-copr":      "repository",
			"import-key":       "key",
		})))
		for _, section := range []map[string]any{doc.Properties.Item, doc.Properties.Settings} {
			properties := section["properties"].(map[string]any)
			Expect(properties["url"]).To(HaveKeyWithValue(sdk.AnnotationSource, "url"))
			Expect(properties["project"]).To(HaveKeyWithValue(sdk.AnnotationSource, "repository"))
			Expect(properties["key"]).To(HaveKeyWithValue(sdk.AnnotationSource, "key"))
		}
	})
})
