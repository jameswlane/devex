package installers

import (
	"context"
	"encoding/json"
	"os"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// The brew manifest's item_from_operand rules stand in for the plugin's
// item-from-operand command where brew cannot run (#1036), so they must
// convert and refuse the same tap-qualified operands it does (#1092, #1142).
var _ = Describe("Brew manifest item_from_operand rules", func() {
	var (
		plugin v2ProcessExecutor
		rules  providers.Provider
	)

	BeforeEach(func() {
		data, err := os.ReadFile("../../../../packages/package-manager-brew/metadata.yaml")
		Expect(err).NotTo(HaveOccurred())
		var manifest struct {
			ItemFromOperand []sdk.OperandRule `yaml:"item_from_operand"`
		}
		Expect(yaml.Unmarshal(data, &manifest)).To(Succeed())
		rules = providers.Provider{Name: "brew", OperandRules: manifest.ItemFromOperand}
		plugin = v2ProcessExecutor{path: buildPluginBinary(context.Background(), "../../../../packages/package-manager-brew", "brew-plugin")}
	})

	It("agrees with the real plugin's conversion", func(ctx SpecContext) {
		convert := func(operand string) (map[string]any, error) {
			req, err := buildPackageRequest(sdk.CommandItemFromOperand, []string{operand}, nil)
			Expect(err).NotTo(HaveOccurred())
			resp, err := plugin.RunPlugin(ctx, "package-manager-brew", req)
			if err != nil {
				return nil, err
			}
			Expect(resp.Results).To(HaveLen(1))
			var item map[string]any
			Expect(json.Unmarshal(resp.Results[0].Data, &item)).To(Succeed())
			return item, nil
		}

		for _, operand := range []string{"acme/tap/mytool", "Acme.Co/my_tap-2/tool@1+x", "acme/homebrewtap/mytool"} {
			want, err := convert(operand)
			Expect(err).NotTo(HaveOccurred(), operand)
			got, ok, err := rules.ItemFromOperand(operand)
			Expect(err).NotTo(HaveOccurred(), operand)
			Expect(ok).To(BeTrue(), operand)
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			Expect(gotJSON).To(MatchJSON(wantJSON), operand)
		}

		for operand, message := range map[string]string{
			"acme/homebrew-tap/mytool":   `invalid Homebrew tap name "acme/homebrew-tap": omit the homebrew- prefix (use "acme/tap")`,
			"acme/HomeBrew-Tools/mytool": `invalid Homebrew tap name "acme/HomeBrew-Tools": omit the homebrew- prefix (use "acme/Tools")`,
			// Only a valid tap name is suggested (#1154).
			"a@b/homebrew-x/y":              `invalid Homebrew tap name "a@b/homebrew-x": must be in user/repo form`,
			"a+b/homebrew-x/y":              `invalid Homebrew tap name "a+b/homebrew-x": must be in user/repo form`,
			"acme/homebrew-x@1/mytool":      `invalid Homebrew tap name "acme/homebrew-x@1": must be in user/repo form`,
			"acme/homebrew-/mytool":         `invalid Homebrew tap name "acme/homebrew-": must be in user/repo form`,
			"acme/homebrew-.x/mytool":       `invalid Homebrew tap name "acme/homebrew-.x": must be in user/repo form`,
			"acme/homebrew-Homebrew-x/tool": `invalid Homebrew tap name "acme/homebrew-Homebrew-x": omit the homebrew- prefix (use "acme/x")`,
			"acme/t..x/mytool":              `invalid Homebrew tap name "acme/t..x": must be in user/repo form`,
			"ac..me/tap/mytool":             `invalid Homebrew tap name "ac..me/tap": must be in user/repo form`,
			"acme/homebrew-t..x/mytool":     `invalid Homebrew tap name "acme/homebrew-t..x": must be in user/repo form`,
			"a../homebrew-tap/mytool@1.2":   `invalid Homebrew tap name "a../homebrew-tap": must be in user/repo form`,
			"user/re@po/pkg":                `invalid Homebrew tap name "user/re@po": must be in user/repo form`,
			"a+b/repo/name":                 `invalid Homebrew tap name "a+b/repo": must be in user/repo form`,
			"acme/tap/-bad":                 `invalid Homebrew package name "acme/tap/-bad"`,
			"acme/tap":                      `invalid Homebrew package name "acme/tap"`,
			"acme/tap/tool/extra":           `invalid Homebrew package name "acme/tap/tool/extra"`,
		} {
			_, err := convert(operand)
			Expect(err).To(MatchError(ContainSubstring(message)), operand)
			_, _, err = rules.ItemFromOperand(operand)
			Expect(err).To(MatchError(providers.ErrOperandRejected), operand)
			Expect(err).To(MatchError(ContainSubstring(message)), operand)
		}

		// The plugin refuses these for another reason first; the rules still
		// refuse them rather than save an item.
		for _, operand := range []string{".x/t..y/z", "acme/t..x/-bad"} {
			_, err := convert(operand)
			Expect(err).To(HaveOccurred(), operand)
			_, _, err = rules.ItemFromOperand(operand)
			Expect(err).To(MatchError(providers.ErrOperandRejected), operand)
		}
	})
})
