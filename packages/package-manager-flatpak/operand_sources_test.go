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
	It("publishes the remote add-flathub adds, which no request names (#1471)", func() {
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationCommandSources, Equal(map[string]any{
			"add-flathub": []any{NewFlatpakPlugin().GetFlathubURL()},
		})))
	})

	It("marks a remote URL", func() {
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationOperandSources, Equal(map[string]any{
			"remote-add": "url",
		})))
		for _, section := range []map[string]any{doc.Properties.Item, doc.Properties.Settings} {
			properties := section["properties"].(map[string]any)
			Expect(properties["url"]).To(HaveKeyWithValue(sdk.AnnotationSource, "url"))
		}
	})
})
