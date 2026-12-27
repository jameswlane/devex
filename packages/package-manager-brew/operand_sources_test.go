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
	It("marks a formula's tap", func() {
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationOperandSources, Equal(map[string]any{
			"install":          "tap",
			"ensure-installed": "tap",
			"upgrade":          "tap",
		})))
	})
})
