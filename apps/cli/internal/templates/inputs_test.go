package templates_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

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
