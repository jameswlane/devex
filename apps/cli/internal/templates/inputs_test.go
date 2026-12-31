package templates_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

var _ = Describe("Template input character length validation (#1520)", func() {
	intPtr := func(v int) *int { return &v }

	DescribeTable("counts grapheme clusters for min and max",
		func(minLen, maxLen *int, value, wantErr string) {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "length-test",
				Name:          "Length Test",
				Version:       "1.0.0",
				Inputs: map[string]templates.TemplateInput{
					"label": {
						Type: "text",
						Validation: &templates.TemplateInputValidation{
							Min: minLen,
							Max: maxLen,
						},
					},
				},
			}

			resolved, err := templates.ResolveInputs(context.Background(), spec, templates.InputResolverOptions{
				Answers:        []string{"label=" + value},
				NonInteractive: true,
			})
			if wantErr == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(resolved["label"]).To(Equal(value))
				return
			}
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
		},
		Entry("precomposed accent fits max", nil, intPtr(4), "Zo\u00eb!", ""),
		Entry("decomposed accent fits max", nil, intPtr(4), "Zoe\u0308!", ""),
		Entry("non-Latin fits max", nil, intPtr(4), "日本語!", ""),
		Entry("precomposed accent exceeds max", nil, intPtr(4), "Zo\u00eb!!", "longer than 4 characters"),
		Entry("decomposed accent exceeds max", nil, intPtr(4), "Zoe\u0308!!", "longer than 4 characters"),
		Entry("precomposed accent meets min", intPtr(4), nil, "Zo\u00eb!", ""),
		Entry("decomposed accent meets min", intPtr(4), nil, "Zoe\u0308!", ""),
		Entry("non-Latin below min rejected despite >=4 bytes", intPtr(4), nil, "日本語", "shorter than 4 characters"),
		Entry("decomposed accent below min rejected despite >=4 bytes", intPtr(4), nil, "Zoe\u0308", "shorter than 4 characters"),
	)
})

var _ = Describe("Template input resolution order (#1516)", func() {
	It("prompts for missing required inputs in deterministic key order (#1516)", func() {
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "prompt-order",
			Name:          "Prompt Order",
			Version:       "1.0.0",
			Inputs: map[string]templates.TemplateInput{
				"zebra": {Type: "text", Required: true},
				"alpha": {Type: "text", Required: true},
				"mid":   {Type: "text", Required: true},
				"beta":  {Type: "text", Required: true},
			},
		}

		for range 30 {
			var order []string
			_, err := templates.ResolveInputs(context.Background(), spec, templates.InputResolverOptions{
				Prompt: func(_ context.Context, key string, _ templates.TemplateInput) (any, error) {
					order = append(order, key)
					return "val", nil
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(order).To(Equal([]string{"alpha", "beta", "mid", "zebra"}))
		}
	})
})
